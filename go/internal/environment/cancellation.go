package environment

import (
	"context"
	"sync"
)

// RunCancellation arbitrates a user's cancellation of a run against its
// final result and write-back: whichever comes first wins.
type RunCancellation struct {
	mu        sync.Mutex
	once      sync.Once
	cancelled chan struct{}
	finishing bool
}

func (c *RunCancellation) done() chan struct{} {
	c.once.Do(func() { c.cancelled = make(chan struct{}) })
	return c.cancelled
}

// Cancel cancels the run unless it is finishing already, and says whether
// it did.
func (c *RunCancellation) Cancel() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.finishing {
		return false
	}
	select {
	case <-c.done():
	default:
		close(c.done())
	}
	return true
}

// Cancelled is closed once the run is cancelled.
func (c *RunCancellation) Cancelled() <-chan struct{} { return c.done() }

// IsCancelled is whether the run was cancelled.
func (c *RunCancellation) IsCancelled() bool {
	select {
	case <-c.done():
		return true
	default:
		return false
	}
}

// Finish starts the run's write-back or finalization, after which no
// cancellation wins; false when the run was cancelled first.
func (c *RunCancellation) Finish() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.IsCancelled() {
		return false
	}
	c.finishing = true
	return true
}

// UntilFinished runs run unless c is cancelled first: ok is false when the
// run was cancelled before it finished, and run, whose context is then
// done, has returned. A nil c runs it to its end.
func UntilFinished[T any](ctx context.Context, c *RunCancellation, run func(context.Context) T) (result T, ok bool) {
	if c == nil {
		return run(ctx), true
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ran := make(chan T, 1)
	go func() { ran <- run(ctx) }()
	select {
	case <-c.Cancelled():
		// The run has stopped once the call returns.
		cancel()
		<-ran
		return result, false
	case result = <-ran:
		return result, c.Finish()
	}
}
