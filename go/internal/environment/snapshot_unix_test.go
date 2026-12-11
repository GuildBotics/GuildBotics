//go:build unix

package environment

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"guildbotics/go/internal/vm"
)

func TestStatusReleasesTheSharedLockWhileADuplicateRemainsOpen(t *testing.T) {
	t.Parallel()
	workspace := t.TempDir()
	dir := SnapshotsDir(workspace)
	path := filepath.Join(dir, vm.SnapshotBuildLock)
	mkdir(t, dir)
	write(t, path, "")
	var duplicate int
	status, err := readSnapshotStatus(workspace, current, func(name string) (*os.File, error) {
		if name != path {
			t.Errorf("opened %s", name)
		}
		file, err := os.Open(name)
		if err == nil {
			// A child can keep this open file description alive until exec.
			duplicate, err = syscall.Dup(int(file.Fd()))
		}
		return file, err
	})
	if err != nil || status.State != SnapshotMissing {
		t.Fatal(status, err)
	}
	defer syscall.Close(duplicate)
	if !free(t, dir) {
		t.Error("the reader's lock outlives the status")
	}
}

func TestALinkIsNotABuiltSnapshot(t *testing.T) {
	t.Parallel()
	workspace := t.TempDir()
	dir := SnapshotsDir(workspace)
	mkdir(t, dir)
	if err := os.Symlink(t.TempDir(), filepath.Join(dir, current)); err != nil {
		t.Fatal(err)
	}
	if got := state(t, workspace, current).State; got != SnapshotMissing {
		t.Errorf("%s", got)
	}
}
