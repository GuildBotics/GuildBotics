package environment

import (
	"context"
	"time"

	"guildbotics/go/internal/base/sampling"
	"guildbotics/go/internal/vm"
	"guildbotics/go/internal/wire"
)

const setupLimit = 1024

// Run keeps the entry and the host processes together until writes settle.
// Each entry releases its area. The last one shuts down the VM.
func (g MicroVM) Run(ctx context.Context, e Entry) (wire.CommandReplyJson, error) {
	settle := e.settle()
	var jobs *GuestJobs
	if e.Processes != nil {
		var err error
		if jobs, err = e.Processes.Take(); err != nil {
			return settle(wire.CommandReplyJson{}, err)
		}
	}
	area, err := g.join(ctx, &e)
	if err != nil {
		refuse(jobs)
		return settle(wire.CommandReplyJson{}, err)
	}
	defer area.close()
	if e.Started != nil {
		e.Started()
	}
	if e.Claude != nil {
		sampling, cancel := context.WithCancel(ctx)
		defer cancel()
		go area.sample(sampling, e.Claude.Contract)
	}
	return g.runEntry(ctx, area, jobs, e)
}

type execution interface {
	Capture(ctx context.Context, argv []string, input []byte, env map[string]string, limit int) ([]byte, error)
	Exec(ctx context.Context, p vm.Process, stop vm.Stop) (vm.Ended, error)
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
		return finishCommand(machine.Exec(ctx, e.Process, e.Stop))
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
		reply, err = finishCommand(machine.Exec(ctx, e.Process, e.Stop))
		return err
	}, sample, record)
	usage.DurationMs = new(uint64(time.Since(started).Milliseconds()))
	record(sample())
	return reply, err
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
