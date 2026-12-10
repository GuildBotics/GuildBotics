package environment

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/vm"
)

const (
	snapshotPrefix = "guildbotics-"
	snapshotKeys   = "intelligences.agent_environment.snapshot."
)

// SnapshotsDir is where the workspace keeps the snapshots of this device.
func SnapshotsDir(workspace string) string {
	return filepath.Join(workspace, ".guildbotics", "local", "agent_environment", "snapshots")
}

// ReadySnapshot is the directory of the workspace's snapshot name, if it is
// ready to boot on: no build running, no failure recorded for it, built.
func ReadySnapshot(workspace, name string) (string, error) {
	dir := SnapshotsDir(workspace)
	notReady := func(state string, params ...string) error {
		return &vm.Failure{Key: snapshotKeys + state, Params: params}
	}
	// What cannot be read fails the command, naming the directory.
	unreadable := func(err error) error {
		return &vm.Failure{Key: "intelligences.agent_environment.filesystem.unavailable", Params: []string{"path", dir}, Cause: err}
	}
	file, err := os.Open(filepath.Join(dir, "build.lock"))
	switch {
	case err == nil:
		lock, err := base.TryLockWholeFile(file, true)
		if lock == nil {
			file.Close()
			if err != nil {
				return "", unreadable(err)
			}
			return "", notReady("building")
		}
		defer lock.Release()
	case !errors.Is(err, fs.ErrNotExist):
		return "", unreadable(err)
	}
	failed, found, err := base.ReadIfPresent(filepath.Join(dir, name+".failed"))
	if err != nil {
		return "", unreadable(err)
	}
	if found {
		return "", notReady("failed", "detail", strings.TrimSpace(string(failed)))
	}
	path := filepath.Join(dir, name)
	info, err := os.Lstat(path)
	if err == nil && info.IsDir() {
		return path, nil
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", unreadable(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", unreadable(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), snapshotPrefix) && entry.IsDir() {
			return "", notReady("stale")
		}
	}
	return "", notReady("missing")
}
