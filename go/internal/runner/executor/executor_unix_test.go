//go:build unix

package executor

import (
	"os"
	"path/filepath"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/vm"

	"golang.org/x/sys/unix"
)

func TestDroppingAnImageLockAllowsSweepingWhileADuplicateRemainsOpen(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	m := NewMicrosandbox(Options{Home: home, Runner: "test"})
	path := filepath.Join(home, vm.ImageLock)
	for _, exclusive := range []bool{false, true} {
		lock, err := m.LockImages(t.Context(), exclusive, func() { t.Fatal("the image lock should be free") })
		if err != nil {
			t.Fatal(err)
		}
		// A child can keep this open file description alive until exec.
		fd, err := unix.Dup(int(lock.lock.File().Fd()))
		if err != nil {
			t.Fatal(err)
		}
		duplicate := os.NewFile(uintptr(fd), path)
		if held, _ := base.TryLock(path); held != nil {
			t.Fatal("the image lock is not held")
		}
		lock.Release()
		held, err := base.TryLock(path)
		if held == nil {
			t.Fatalf("the released lock is still held: %v", err)
		}
		held.Release()
		duplicate.Close()
	}
}
