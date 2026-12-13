package environment

import (
	"context"
	"log/slog"

	"guildbotics/go/internal/vm"
	"guildbotics/go/internal/wire"
)

const setupLimit = 1024

// Run boots the microVM, runs the host's processes in it while the entry
// runs, and stops it once entry.Settle has taken the entry's reply: a write
// the member window accepted before the entry ended still finishes in it.
func (g MicroVM) Run(ctx context.Context, e Entry) (wire.CommandReplyJson, error) {
	settle := e.settle()
	var jobs *GuestJobs
	if e.Processes != nil {
		var err error
		if jobs, err = e.Processes.Take(); err != nil {
			return settle(wire.CommandReplyJson{}, err)
		}
	}
	machine, err := g.start(ctx, e)
	if err != nil {
		refuse(jobs)
		return settle(wire.CommandReplyJson{}, err)
	}
	defer machine.Close()
	return settleBeforeStopping(func() (wire.CommandReplyJson, error) {
		return g.ran(ctx, machine, e)
	}, settle, func(stopped <-chan struct{}) {
		if jobs != nil {
			serve(ctx, machine, jobs, e, stopped)
		}
	})
}

func (g MicroVM) start(ctx context.Context, e Entry) (*vm.Machine, error) {
	boot := e.Boot
	boot.Log = g.Log
	return g.Runtime.Start(ctx, boot)
}

// ran starts the guest entry in the microVM and collects its reply.
func (g MicroVM) ran(ctx context.Context, machine *vm.Machine, e Entry) (wire.CommandReplyJson, error) {
	// IPv6 goes before tools use resolvers: the policy and upstreams are IPv4.
	if _, err := machine.Capture(ctx, []string{"sh", "-ec", "echo 1 > /proc/sys/net/ipv6/conf/all/disable_ipv6"}, nil, nil, setupLimit); err != nil {
		return wire.CommandReplyJson{}, err
	}
	// A named disk keeps on the host what its files once took until the
	// guest discards the blocks: give back what earlier commands deleted.
	trim := []string{"sh", "-ec", `for d; do fstrim "$d"; done`, "sh"}
	for _, m := range e.Boot.Mounts {
		if m.Volume != "" && !m.Readonly {
			trim = append(trim, m.Guest)
		}
	}
	if len(trim) > 4 {
		if _, err := machine.Capture(ctx, trim, nil, nil, setupLimit); err != nil {
			g.log().Warn("Discarding the unused blocks of named disks failed", "error", err)
		}
	}
	return finishCommand(machine.Exec(ctx, e.Process, e.Stop))
}

func (g MicroVM) log() *slog.Logger {
	if g.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return g.Log
}

// serve runs the host's processes in the microVM until stopped, then those
// it accepted before.
func serve(ctx context.Context, machine *vm.Machine, jobs *GuestJobs, e Entry, stopped <-chan struct{}) {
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
