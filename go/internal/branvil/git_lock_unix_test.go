//go:build unix

package branvil

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"guildbotics/go/internal/base"
)

func TestAGitChildHoldsTheServiceLockAfterItsParentClosesIt(t *testing.T) {
	var logged bytes.Buffer
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	layout := Layout(t.TempDir())
	if err := layout.Create(); err != nil {
		t.Fatal(err)
	}
	first, err := layout.gitLock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	program, err := exec.LookPath("cat")
	if err != nil {
		t.Fatal(err)
	}
	git := newGit(layout, program, 1, 10*time.Second)
	git.lock = first
	child := base.Command(t.Context(), git.program, nil, []string{}, string(layout))
	child.Stdin = reader
	child.SysProcAttr, child.ExtraFiles = groupAttr(), git.extraFiles()
	if err := child.Start(); err != nil {
		reader.Close()
		t.Fatal(err)
	}
	reader.Close()
	defer child.Process.Kill()
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	// The child cannot exit before the pipe is closed. A restart must
	// honor the file description the child still holds.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if lock, err := layout.gitLock(ctx); !errors.Is(err, context.Canceled) {
		if lock != nil {
			lock.Close()
		}
		t.Fatalf("another service obtained the running child's lock: %v", err)
	}
	if !bytes.Contains(logged.Bytes(), []byte("waiting for Git")) {
		t.Error(logged.String())
	}
	writer.Close()
	if err := child.Wait(); err != nil {
		t.Fatal(err)
	}
	after, err := layout.gitLock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer after.Close()
}

func TestCommandTimeoutLetsGitReleaseItsRefLock(t *testing.T) {
	t.Parallel()
	layout := Layout(t.TempDir())
	if err := layout.Create(); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(string(layout), "git-fixture")
	script := `#!/bin/sh
trap 'rm -f held.lock; exit 0' TERM
: > held.lock
: > ready
while :; do sleep 1; done
`
	if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	git := newGit(layout, program, 1, time.Second)
	if _, err := git.run(t.Context(), "", "command"); err == nil {
		t.Fatal("the command did not time out")
	}
	if _, err := os.Stat(filepath.Join(string(layout), "ready")); err != nil {
		t.Fatal("the command never reached its ref update")
	}
	if _, err := os.Stat(filepath.Join(string(layout), "held.lock")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the timeout left a lock: %v", err)
	}
}
