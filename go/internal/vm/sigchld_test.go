//go:build unix

package vm

import (
	"context"
	"os/exec"
	"sync"
	"sync/atomic"
	"testing"

	"guildbotics/go/internal/vm/vmtest"
)

var sigchldRoles = map[string]func() int{
	"sigchld": func() int { return vmtest.Checked(childrenEndDuringBoot) },
}

// childrenEndDuringBoot boots a microVM whose SDK installs its SIGCHLD
// handler off the signal stack while children of this process end.
func childrenEndDuringBoot(ctx context.Context, c *vmtest.Checks, _, _ string) {
	r := &Runtime{}
	m := r.machine("guildbotics-0123456789ab", discard())
	m.stop = func() {}
	_, err := r.boot(ctx, m, func(ctx context.Context) error {
		if err := vmtest.InstallSdkSigchld(); err != nil {
			return err
		}
		var children sync.WaitGroup
		var failed atomic.Int32
		for range 8 {
			children.Go(func() {
				for range 50 {
					if exec.CommandContext(ctx, "true").Run() != nil {
						failed.Add(1)
					}
				}
			})
		}
		children.Wait()
		c.Expect(failed.Load() == 0, "%d children failed", failed.Load())
		return nil
	})
	c.Expect(err == nil, "booting: %v", err)
}

func TestChildrenEndingWhileTheSdkInstallsItsSigchldHandlerLeaveTheProcessRunning(t *testing.T) {
	t.Parallel()
	vmtest.InRole(t, "sigchld")
}
