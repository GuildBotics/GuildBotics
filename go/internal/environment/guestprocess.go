package environment

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"guildbotics/go/internal/vm"
)

// GuestProcesses carry the host's requests to run a process, Git, in a
// command's running microVM: never a host path, never a credential.
type GuestProcesses struct {
	live     sync.Map
	jobs     chan GuestJob
	mu       sync.Mutex
	taken    bool
	location *[2]string
	// closed is closed once the microVM takes no more jobs, and finished
	// once it has answered those it took.
	closed, finished chan struct{}
}

// LivePath resolves a session capture while the VM is still running.
func (c *GuestProcesses) LivePath(path string) string {
	if live, ok := c.live.Load(path); ok {
		return live.(string)
	}
	return path
}

// GuestJob is one process for the microVM to run by Deadline; Reply takes
// how it ended.
type GuestJob struct {
	Process  vm.GuestProcess
	Deadline time.Time
	Reply    chan<- GuestResult
}

// GuestResult is how a guest process ended.
type GuestResult struct {
	Output vm.Output
	Err    error
}

// NewGuestProcesses is a channel no microVM has taken yet.
func NewGuestProcesses() *GuestProcesses {
	return &GuestProcesses{
		jobs: make(chan GuestJob, 1), closed: make(chan struct{}), finished: make(chan struct{}),
	}
}

// SetLocation records the runner and slot of the checkout the processes
// run in, once.
func (c *GuestProcesses) SetLocation(runner, slot string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.location == nil {
		c.location = &[2]string{runner, slot}
	}
}

// Location is the runner and slot the processes run in, if one was set.
func (c *GuestProcesses) Location() (runner, slot string, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.location == nil {
		return "", "", false
	}
	return c.location[0], c.location[1], true
}

func guestClosed() error { return &vm.Failure{Key: "capabilities.member_git.guest_closed"} }

// Execute runs p in the microVM, waiting five minutes at most.
func (c *GuestProcesses) Execute(ctx context.Context, p vm.GuestProcess) (vm.Output, error) {
	return c.ExecuteUntil(ctx, p, time.Now().Add(5*time.Minute))
}

// ExecuteUntil runs p in the microVM by deadline. A process the microVM
// took runs to its end even when ctx ends first.
func (c *GuestProcesses) ExecuteUntil(ctx context.Context, p vm.GuestProcess, deadline time.Time) (vm.Output, error) {
	if len(p.Argv) == 0 || strings.ContainsRune(p.Cwd, 0) ||
		slices.ContainsFunc(p.Argv, func(a string) bool { return strings.ContainsRune(a, 0) }) {
		return vm.Output{}, &vm.Failure{Key: "capabilities.member_git.invalid_path"}
	}
	reply := make(chan GuestResult, 1)
	sending, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	select {
	case <-c.closed:
		return vm.Output{}, guestClosed()
	default:
	}
	select {
	case c.jobs <- GuestJob{Process: p, Deadline: deadline, Reply: reply}:
	case <-c.closed:
		return vm.Output{}, guestClosed()
	case <-sending.Done():
		return vm.Output{}, guestClosed()
	}
	select {
	case result := <-reply:
		return result.Output, result.Err
	case <-ctx.Done():
		return vm.Output{}, guestClosed()
	case <-c.finished:
		select {
		case result := <-reply:
			return result.Output, result.Err
		default:
			return vm.Output{}, guestClosed()
		}
	}
}

// Take gives the microVM the jobs, once.
func (c *GuestProcesses) Take() (*GuestJobs, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.taken {
		return nil, guestClosed()
	}
	c.taken = true
	return &GuestJobs{c}, nil
}

// GuestJobs are the jobs a microVM takes.
type GuestJobs struct{ c *GuestProcesses }

// Jobs are the jobs as they come.
func (j *GuestJobs) Jobs() <-chan GuestJob { return j.c.jobs }

// Close takes no more jobs and returns those already accepted, to be run;
// Done must follow once they are answered.
func (j *GuestJobs) Close() []GuestJob {
	close(j.c.closed)
	var left []GuestJob
	for {
		select {
		case job := <-j.c.jobs:
			left = append(left, job)
		default:
			return left
		}
	}
}

// Done says the jobs taken are all answered.
func (j *GuestJobs) Done() { close(j.c.finished) }
