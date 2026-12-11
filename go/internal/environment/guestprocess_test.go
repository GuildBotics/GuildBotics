package environment

import (
	"context"
	"testing"
	"testing/synctest"

	"guildbotics/go/internal/vm"
)

func gitStatus() vm.GuestProcess {
	return vm.GuestProcess{
		Argv: []string{"git", "status"}, Cwd: "/clones/work",
		Env: map[string]string{"GIT_TERMINAL_PROMPT": "0"}, Stdin: []byte("input\x00"), Limit: 1024,
	}
}

func TestOnlyTheVMOwnerTakesTheJobsAndRawResultsCrossUnchanged(t *testing.T) {
	t.Parallel()
	c := NewGuestProcesses()
	jobs, err := c.Take()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Take(); err == nil {
		t.Fatal("the jobs were taken twice")
	}
	type ran struct {
		output vm.Output
		err    error
	}
	result := make(chan ran)
	go func() {
		output, err := c.Execute(t.Context(), gitStatus())
		result <- ran{output, err}
	}()
	job := <-jobs.Jobs()
	if job.Process.Cwd != "/clones/work" || string(job.Process.Stdin) != "input\x00" {
		t.Errorf("%+v", job.Process)
	}
	job.Reply <- GuestResult{Output: vm.Output{Code: 7, Stdout: []byte("raw\xff"), Stderr: []byte("reason")}}
	got := <-result
	if got.err != nil || got.output.Code != 7 || string(got.output.Stdout) != "raw\xff" || string(got.output.Stderr) != "reason" {
		t.Errorf("%+v %v", got.output, got.err)
	}
	if left := jobs.Close(); len(left) != 0 {
		t.Errorf("%d jobs left", len(left))
	}
	jobs.Done()
	if _, err := c.Execute(t.Context(), gitStatus()); err == nil {
		t.Error("a closed channel took a job")
	}
}

func TestInvalidInputFailsWithoutEnqueuingAndDisconnectionKeepsAnAcceptedJob(t *testing.T) {
	t.Parallel()
	c := NewGuestProcesses()
	jobs, _ := c.Take()
	invalid := gitStatus()
	invalid.Argv = nil
	for _, p := range []vm.GuestProcess{invalid, {Argv: []string{"git", "a\x00b"}}, {Argv: []string{"git"}, Cwd: "/\x00"}} {
		if _, err := c.Execute(t.Context(), p); err == nil {
			t.Errorf("%q ran", p.Argv)
		}
	}
	select {
	case job := <-jobs.Jobs():
		t.Fatalf("%q was enqueued", job.Process.Argv)
	default:
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error)
	go func() {
		_, err := c.Execute(ctx, gitStatus())
		done <- err
	}()
	job := <-jobs.Jobs()
	cancel()
	if err := <-done; err == nil {
		t.Error("a requester that left got a result")
	}
	if job.Process.Argv[1] != "status" {
		t.Errorf("%q", job.Process.Argv)
	}
	// The job taken still runs; its answer goes nowhere.
	job.Reply <- GuestResult{}
}

func TestJobsAcceptedBeforeTheMicroVMStopsStillRun(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := NewGuestProcesses()
		jobs, _ := c.Take()
		done := make(chan error)
		go func() {
			_, err := c.Execute(t.Context(), gitStatus())
			done <- err
		}()
		synctest.Wait()
		left := jobs.Close()
		if len(left) != 1 {
			t.Fatalf("%d jobs left", len(left))
		}
		left[0].Reply <- GuestResult{}
		jobs.Done()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
}
