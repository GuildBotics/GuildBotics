//go:build unix

package vm

import (
	"context"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	"guildbotics/go/internal/vm/vmtest"

	msb "github.com/superradcompany/microsandbox/sdk/go"
)

var sigchldRoles = map[string]func() int{
	"sigchld":           func() int { return vmtest.Checked(childrenEndDuringBoot) },
	"sigchld-unwatched": func() int { return vmtest.Checked(childrenEndUnwatched) },
}

// Run the real SDK up to its first child. The fake runtime records the
// probe and fails before any microVM starts.
func childrenEnd(ctx context.Context, c *vmtest.Checks, during bool) {
	// The SDK reserves room for Unix socket names below its home.
	home, err := os.MkdirTemp("/tmp", "gb-")
	if c.Expect(err == nil, "temporary home: %v", err); err != nil {
		return
	}
	defer os.RemoveAll(home)
	exits := make(chan os.Signal, 1)
	signal.Notify(exits, syscall.SIGCHLD)
	defer signal.Stop(exits)
	handler := vmtest.Sigchld()
	files := fstest.MapFS{
		"msb": {Data: []byte(`#!/bin/sh
echo "$1" > "$MSB_HOME/probe"
exit 1
`), Mode: 0o755},
		"libkrunfw": vmtest.Bundle["libkrunfw"],
	}
	r, err := Open(ctx, home, files)
	if c.Expect(err == nil, "opening: %v", err); err != nil {
		return
	}
	disk := filepath.Join(home, "disk.raw")
	if err := os.WriteFile(disk, make([]byte, 4096), 0o600); err != nil {
		c.Expect(false, "creating disk: %v", err)
		return
	}
	const name = "guildbotics-0123456789ab"
	probe := func(ctx context.Context) error {
		_, err := msb.CreateSandbox(ctx, name, msb.WithImageDisk(disk, "ext4"))
		arg, readErr := os.ReadFile(filepath.Join(home, "probe"))
		c.Expect(err != nil && readErr == nil && string(arg) == "__launch-protocol\n", "runtime probe %q: %v, %v", arg, err, readErr)
		c.Expect(handler != 0 && vmtest.Sigchld() == handler, "SDK changed the SIGCHLD handler")
		return nil
	}
	if !during {
		probe(ctx)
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
	if during {
		m := r.machine(name, discard())
		m.stop = func() {}
		_, err = r.boot(ctx, m, probe)
		c.Expect(err == nil, "booting: %v", err)
	}
	children.Wait()
	c.Expect(failed.Load() == 0, "%d children failed", failed.Load())
	select {
	case <-exits:
	case <-time.After(time.Second):
		c.Expect(false, "Go did not receive SIGCHLD")
	}
}

func childrenEndDuringBoot(ctx context.Context, c *vmtest.Checks, _, _ string) {
	childrenEnd(ctx, c, true)
}

func TestChildrenEndingWhileTheSdkInstallsItsSigchldHandlerLeaveTheProcessRunning(t *testing.T) {
	t.Parallel()
	vmtest.InRole(t, "sigchld")
}

// Exercise the first probe without any boot watcher.
func childrenEndUnwatched(ctx context.Context, c *vmtest.Checks, _, _ string) {
	childrenEnd(ctx, c, false)
}

func TestChildrenEndingBeforeTheWatchLooksLeaveTheProcessRunning(t *testing.T) {
	t.Parallel()
	vmtest.InRole(t, "sigchld-unwatched")
}
