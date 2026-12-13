package vm

import (
	"context"
	"log/slog"
	"path/filepath"
	"sync"
)

// tracked are the microVMs of a runtime that boot or run, by name: nil
// while one boots.
type tracked struct {
	sync.Mutex
	machines map[string]*Machine
	// changed is closed, and replaced, when a microVM is gone.
	changed chan struct{}
}

// machine is a microVM to boot as name, tracked from now until it is closed.
func (r *Runtime) machine(name string, log *slog.Logger) *Machine {
	r.tracked.Lock()
	defer r.tracked.Unlock()
	if r.tracked.machines == nil {
		r.tracked.machines = map[string]*Machine{}
		r.tracked.changed = make(chan struct{})
	}
	r.tracked.machines[name] = nil
	return &Machine{name: name, log: log, runtime: r}
}

// live is whether the microVM name boots or runs.
func (r *Runtime) live(name string) bool {
	r.tracked.Lock()
	defer r.tracked.Unlock()
	_, ok := r.tracked.machines[name]
	return ok
}

func (r *Runtime) forget(name string) {
	r.tracked.Lock()
	defer r.tracked.Unlock()
	delete(r.tracked.machines, name)
	close(r.tracked.changed)
	r.tracked.changed = make(chan struct{})
}

// boot runs create, which boots m, past ctx: m is the caller's if create
// ends while it waits, and closed otherwise.
func (r *Runtime) boot(ctx context.Context, m *Machine, create func(context.Context) error) (*Machine, error) {
	booted := make(chan error, 1)
	var handoff sync.Mutex
	waiting := true
	go func() {
		unwatch := watchSigchld()
		err := create(context.WithoutCancel(ctx))
		unwatch()
		if err != nil {
			if ctx.Err() == nil && (m.removeFailedSandbox || m.sandbox != nil) {
				err = WithBootLogs(err, r.readBootLogs(m.name))
			}
			m.Close()
		} else {
			r.tracked.Lock()
			r.tracked.machines[m.name] = m
			r.tracked.Unlock()
		}
		handoff.Lock()
		gave := waiting
		if gave {
			booted <- err
		}
		handoff.Unlock()
		if !gave {
			m.Close()
		}
	}()
	select {
	case err := <-booted:
		if err != nil {
			return nil, err
		}
		return m, nil
	case <-ctx.Done():
		handoff.Lock()
		waiting = false
		handoff.Unlock()
		// A microVM handed over as the caller left is the boot's to close.
		select {
		case err := <-booted:
			if err == nil {
				go m.Close()
			}
		default:
		}
		return nil, ctx.Err()
	}
}

// Drain waits, for stopTimeout at most and while ctx lasts, for the
// microVMs that boot or run to be closed, then closes those that run. Call
// it once nothing starts a microVM any more, before the process exits: what
// still boots then is left to the sweep of the next Open and Start.
func (r *Runtime) Drain(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, stopTimeout)
	defer cancel()
	for {
		r.tracked.Lock()
		left, changed := len(r.tracked.machines), r.tracked.changed
		r.tracked.Unlock()
		if left == 0 {
			return
		}
		select {
		case <-changed:
			continue
		case <-ctx.Done():
		}
		break
	}
	var closing sync.WaitGroup
	r.tracked.Lock()
	for _, m := range r.tracked.machines {
		if m != nil {
			closing.Go(m.Close)
		}
	}
	r.tracked.Unlock()
	closing.Wait()
}

// volumes is the runtime's directory of named volumes.
func (r *Runtime) volumes() string { return filepath.Join(r.home, "volumes") }
