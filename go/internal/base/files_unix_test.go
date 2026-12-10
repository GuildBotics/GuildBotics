//go:build unix

package base

import (
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// A child being spawned keeps the same open file description until exec.
func TestReleasingTheLockFreesItWhileADuplicateRemainsOpen(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "duplicate.lock")
	held := tryLockAt(t, path)
	duplicate, err := unix.Dup(int(held.File().Fd()))
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(duplicate)
	if tryLockAt(t, path) != nil {
		t.Fatal("a second holder took the lock")
	}
	held.Release()
	again := tryLockAt(t, path)
	if again == nil {
		t.Fatal("the lock stayed held by the duplicate")
	}
	again.Release()
}
