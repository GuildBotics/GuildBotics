package environment

import (
	"context"
	"encoding/json/v2"
	"log/slog"
	"path"
	"slices"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/vm"
	"guildbotics/go/internal/wire"
)

// worktreeLimit, changesLimit and setupLimit bound what the guest answers:
// the copy's manifest, the changes it made, a setup step's output.
const (
	copiedLimit  = 64 << 20
	changesLimit = 1 << 30
	setupLimit   = 1024
)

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
	if c := e.Worktree; c != nil && c.Upload == nil {
		if err := c.Validate(); err != nil {
			return nil, err
		}
	}
	boot := bootOf(e)
	boot.Log = g.Log
	return g.Runtime.Start(ctx, boot)
}

// bootOf is the microVM e boots: a worktree the host copies in is bound
// read-only at WorktreeSource, where the guest copies it from.
func bootOf(e Entry) vm.Boot {
	boot := e.Boot
	if c := e.Worktree; c != nil && c.Upload == nil {
		boot.Mounts = append(slices.Clip(boot.Mounts), vm.Mount{Guest: WorktreeSource, Host: c.Host, Readonly: true})
	}
	return boot
}

// ran sets the microVM up for the entry, runs it, and has the worktree
// returned for a reply that is no failure.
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
	for _, link := range e.Links {
		if _, err := machine.Capture(ctx, []string{"sh", "-ec", linkScript(link)}, nil, nil, setupLimit); err != nil {
			return wire.CommandReplyJson{}, &vm.Failure{Key: "intelligences.agent_environment.runtime.link_taken",
				Params: []string{"target", link.Target, "name", link.Name}}
		}
	}
	c := e.Worktree
	var copied []byte
	if c != nil {
		var err error
		if copied, err = g.copyWorktree(ctx, machine, e); err != nil {
			return wire.CommandReplyJson{}, &vm.Failure{Key: "intelligences.agent_environment.runtime.worktree_copy_failed", Cause: err}
		}
	}
	ended, err := machine.Exec(ctx, e.Process, e.Stop)
	return finishCommand(ended, err, func() error {
		if c == nil {
			return nil
		}
		changes, err := machine.Capture(ctx, worktreeArgv("changes", c), copied, e.Process.Env, changesLimit)
		if err != nil {
			return &vm.Failure{Key: "intelligences.agent_environment.runtime.worktree_changes_failed", Cause: err}
		}
		return returnWorktree(ctx, c, copied, changes, e.BeginWriteBack)
	})
}

// copyWorktree gives the guest the worktree, as a client uploaded it or as
// the host lists it, and is what the guest copied.
func (g MicroVM) copyWorktree(ctx context.Context, machine *vm.Machine, e Entry) ([]byte, error) {
	c := e.Worktree
	operation, input := "receive", any(c.Upload)
	if c.Upload == nil {
		manifest, err := base.ListWorktree(g.Git, c.Host, c.Excluded)
		if err != nil {
			return nil, err
		}
		operation, input = "copy", manifest
	}
	data, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	return machine.Capture(ctx, worktreeArgv(operation, c), data, e.Process.Env, copiedLimit)
}

func (g MicroVM) log() *slog.Logger {
	if g.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return g.Log
}

// returnWorktree returns the changes the guest made to c: to the client
// that uploaded it, or written back to the host. A run cancelled first,
// begin false, returns nothing.
func returnWorktree(ctx context.Context, c *WorktreeCopy, copied, changes []byte, begin func() bool) error {
	if begin != nil && !begin() {
		return &vm.Failure{Key: "app_api.errors.command_cancelled_by_user"}
	}
	if c.Upload != nil {
		c.Returned.Set(changes)
		return nil
	}
	return WriteBack(ctx, c, copied, changes)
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

func worktreeArgv(operation string, c *WorktreeCopy) []string {
	return append([]string{"/opt/guildbotics/venv/bin/python", "-B", "-m", "guildbotics.guest.worktree_copy",
		operation, WorktreeSource, c.Guest}, c.Excluded...)
}

// linkScript links the name under the microVM's home to its target, making
// the directories it is in. No link is inside another, so making it never
// goes through one; one already there, as the snapshot left it, fails it.
func linkScript(link Link) string {
	name := GuestHome + "/" + link.Name
	return base.ShellJoin("mkdir", "-p", "--", path.Dir(name)) + "\n" + base.ShellJoin("ln", "-sT", "--", link.Target, name)
}
