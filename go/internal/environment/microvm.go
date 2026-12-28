package environment

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"guildbotics/go/internal/base/sampling"
	"guildbotics/go/internal/vm"
	"guildbotics/go/internal/wire"
)

const setupLimit = 1024

// Run keeps the entry and the host processes together until writes settle.
// Claude entries release just their own area until the last one leaves.
func (g MicroVM) Run(ctx context.Context, e Entry) (wire.CommandReplyJson, error) {
	settle := e.settle()
	var jobs *GuestJobs
	if e.Processes != nil {
		var err error
		if jobs, err = e.Processes.Take(); err != nil {
			return settle(wire.CommandReplyJson{}, err)
		}
	}
	if e.Claude != nil {
		area, err := g.join(ctx, &e)
		if err != nil {
			refuse(jobs)
			return settle(wire.CommandReplyJson{}, err)
		}
		defer area.close()
		sampling, cancel := context.WithCancel(ctx)
		defer cancel()
		go area.sample(sampling, e.Claude.Contract)
		return g.runEntry(ctx, area, jobs, e)
	}
	machine, err := g.start(ctx, &e)
	if err != nil {
		refuse(jobs)
		return settle(wire.CommandReplyJson{}, err)
	}
	defer machine.Close()
	return g.runEntry(ctx, machine, jobs, e)
}

type execution interface {
	booted
	Metrics(context.Context) (vm.Metrics, error)
	RunGuest(context.Context, vm.GuestProcess, map[string]string, time.Time, <-chan struct{}) (vm.Output, error)
}

func (g MicroVM) runEntry(ctx context.Context, machine execution, jobs *GuestJobs, e Entry) (wire.CommandReplyJson, error) {
	settle := e.settle()
	return settleBeforeStopping(func() (wire.CommandReplyJson, error) {
		return g.measured(ctx, machine, e)
	}, settle, func(stopped <-chan struct{}) {
		if jobs != nil {
			serve(ctx, machine, jobs, e, stopped)
		}
	})
}

// measured samples until the entry returns. Settlement may wait for the
// Hub to acknowledge these counters, so it is outside the timed interval.
func (g MicroVM) measured(ctx context.Context, machine execution, e Entry) (reply wire.CommandReplyJson, err error) {
	usage := e.Usage
	if usage == nil {
		return g.runProcess(ctx, machine, e)
	}
	sample := func() *vm.Metrics {
		sampleCtx, cancel := context.WithTimeout(ctx, sampling.Interval)
		defer cancel()
		m, err := machine.Metrics(sampleCtx)
		if err != nil {
			return nil
		}
		return &m
	}
	record := func(m *vm.Metrics) {
		if m != nil {
			usage.CPUMs = sampling.MaxKnown(usage.CPUMs, new(m.CPUMs()))
			usage.GuestPeakMemoryMiB = sampling.MaxKnown(usage.GuestPeakMemoryMiB, m.GuestMiB())
		}
	}
	started := time.Now()
	err = sampling.Observe(func() error {
		reply, err = g.runProcess(ctx, machine, e)
		return err
	}, sample, record)
	usage.DurationMs = new(uint64(time.Since(started).Milliseconds()))
	record(sample())
	return reply, err
}

func (g MicroVM) start(ctx context.Context, e *Entry) (*vm.Machine, error) {
	boot := e.Boot
	boot.Log = g.Log
	return g.Runtime.Start(ctx, boot)
}

// booted is what ran asks of the microVM it runs the entry in.
type booted interface {
	Capture(ctx context.Context, argv []string, input []byte, env map[string]string, limit int) ([]byte, error)
	Exec(ctx context.Context, p vm.Process, stop vm.Stop) (vm.Ended, error)
}

func (g MicroVM) runProcess(ctx context.Context, machine execution, e Entry) (wire.CommandReplyJson, error) {
	if e.Claude != nil {
		return finishCommand(machine.Exec(ctx, e.Process, e.Stop))
	}
	return g.ran(ctx, machine, e)
}

// ran starts the guest entry in the microVM and collects its reply.
func (g MicroVM) ran(ctx context.Context, machine booted, e Entry) (wire.CommandReplyJson, error) {
	// IPv6 goes before tools use resolvers: the policy and upstreams are IPv4.
	if _, err := machine.Capture(ctx, []string{"sh", "-ec", "echo 1 > /proc/sys/net/ipv6/conf/all/disable_ipv6"}, nil, nil, setupLimit); err != nil {
		return wire.CommandReplyJson{}, err
	}
	if setup := diskSetup(e.Boot.Mounts); setup != nil {
		if _, err := machine.Capture(ctx, setup, nil, nil, setupLimit); err != nil {
			g.log().Warn("Discarding the unused blocks of named disks failed", "error", err)
		}
	}
	return finishCommand(machine.Exec(ctx, e.Process, e.Stop))
}

// diskSetup is the guest command that readies the writable named disks of
// mounts, nil without one. Go removes build cache entries only after five
// days unused, never by size, and a full cache stops every command that
// writes there: a build cache with less than a quarter of its capacity
// free starts empty. A named disk keeps on the host what its files once
// took until the guest discards the blocks: then every disk gives back
// what earlier commands deleted.
func diskSetup(mounts []vm.Mount) []string {
	var caches, disks []string
	for _, m := range mounts {
		if m.Volume == "" || m.Readonly {
			continue
		}
		if strings.HasPrefix(m.Volume, BuildCacheVolumePrefix) {
			caches = append(caches, m.Guest)
		}
		disks = append(disks, m.Guest)
	}
	if disks == nil {
		return nil
	}
	const script = `while [ "$1" != -- ]; do
  if df -Pk "$1" | awk 'NR == 2 {low = $4 * 4 < $2} END {exit !low}'; then find "$1" -mindepth 1 -delete; fi
  shift
done
shift
for d; do fstrim "$d"; done`
	return append(append(append([]string{"sh", "-ec", script, "sh"}, caches...), "--"), disks...)
}

func (g MicroVM) log() *slog.Logger {
	if g.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return g.Log
}

// serve runs the host's processes in the microVM until stopped, then those
// it accepted before.
func serve(ctx context.Context, machine execution, jobs *GuestJobs, e Entry, stopped <-chan struct{}) {
	run := func(job GuestJob) {
		output, err := machine.RunGuest(ctx, job.Process, e.Process.Env, job.Deadline, e.Stop.Cancelled)
		job.Reply <- GuestResult{Output: output, Err: err}
	}
	for {
		select {
		case job := <-jobs.Jobs():
			run(job)
		case <-stopped:
			for _, job := range jobs.Close() {
				run(job)
			}
			jobs.Done()
			return
		}
	}
}

// refuse answers the jobs of a microVM that never ran as closed.
func refuse(jobs *GuestJobs) {
	if jobs == nil {
		return
	}
	for _, job := range jobs.Close() {
		job.Reply <- GuestResult{Err: guestClosed()}
	}
	jobs.Done()
}
