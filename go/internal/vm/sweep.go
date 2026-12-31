package vm

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"guildbotics/go/internal/base"

	msb "github.com/superradcompany/microsandbox/sdk/go"
)

// staleAfter is the age past which what a microVM leaves is taken for a
// leftover of one that no process removed.
const staleAfter = 10 * time.Minute

// ownName is whether name is one Start gives a microVM: the prefix and
// twelve hex digits.
func ownName(name string) bool {
	id, ok := strings.CutPrefix(name, "guildbotics-")
	return ok && len(id) == 12 && strings.Trim(id, "0123456789abcdefABCDEF") == ""
}

// ownDisk is whether name is one of a microVM's named disks.
func ownDisk(name string) bool {
	at := strings.LastIndexByte(name, '-')
	if at < 0 {
		return false
	}
	_, err := strconv.ParseUint(name[at+1:], 10, 32)
	return err == nil && ownName(name[:at])
}

// removeStaleClones removes from dir the clones of the snapshot's disk that
// microVMs not live left, older than staleAfter.
func removeStaleClones(dir string, live func(name string) bool, now time.Time, log *slog.Logger) {
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Warn("the clones of the snapshot's disk could not be listed", "error", err)
	}
	for _, entry := range entries {
		// Linux can also have raw clones left by a previous build.
		name, suffix, _ := strings.Cut(entry.Name(), ".")
		if (suffix != "raw" && suffix != "qcow2") || !ownName(name) || live(name) {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() || now.Sub(info.ModTime()) < staleAfter {
			continue
		}
		if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
			log.Warn("a leftover clone could not be removed", "path", entry.Name(), "error", err)
		}
	}
}

// storedVolume is a named volume as the runtime lists it.
type storedVolume struct {
	name    string
	disk    bool
	created time.Time
}

// volumeStore lists and removes the runtime's named volumes, and the
// microVMs they belong to.
type volumeStore struct {
	list   func(context.Context) ([]storedVolume, error)
	remove func(ctx context.Context, name string) error
	// status is the state of the microVM name; destroy removes it.
	status  func(ctx context.Context, name string) (msb.SandboxStatus, error)
	destroy func(ctx context.Context, name string) error
}

// endedStates are the states of a microVM that runs no more: one of ours in them
// was left by a process that ended before removing it (a crash while it
// booted leaves it crashed), and its disks are removed only with it.
var endedStates = []msb.SandboxStatus{msb.SandboxStatusCreated, msb.SandboxStatusStopped, msb.SandboxStatusCrashed}

func sdkVolumes(list func(context.Context) ([]*msb.Volume, error)) volumeStore {
	return volumeStore{
		list: func(ctx context.Context) ([]storedVolume, error) {
			handles, err := list(ctx)
			volumes := make([]storedVolume, 0, len(handles))
			for _, h := range handles {
				if h.Kind() != msb.VolumeKindDisk || !ownDisk(h.Name()) {
					continue
				}
				info, err := h.Info(ctx)
				if msb.IsKind(err, msb.ErrVolumeNotFound) {
					continue
				}
				if err != nil {
					return nil, err
				}
				if info.CreatedAt != nil {
					volumes = append(volumes, storedVolume{h.Name(), true, *info.CreatedAt})
				}
			}
			return volumes, err
		},
		remove: msb.RemoveVolume,
		status: func(ctx context.Context, name string) (msb.SandboxStatus, error) {
			handle, err := msb.GetSandbox(ctx, name)
			if err != nil {
				return "", err
			}
			return handle.Status(ctx)
		},
		destroy: destroySandbox,
	}
}

func destroySandbox(ctx context.Context, name string) error {
	handle, err := msb.GetSandbox(ctx, name)
	if err == nil {
		err = handle.Destroy(ctx)
	}
	// As when its own process removes it: one that does not stop is killed.
	if err != nil && !gone(err) && handle != nil {
		err = handle.Destroy(ctx, msb.WithDestroyForce())
	}
	return err
}

// removeStaleDisks removes the microVMs' disks older than staleAfter, which
// no process removed, with their microVM when it has ended, then the name
// locks of microVMs' disks that are gone.
func removeStaleDisks(ctx context.Context, store volumeStore, volumes string, now time.Time, log *slog.Logger) {
	stored, err := store.list(ctx)
	if err != nil {
		log.Warn("the runtime's volumes could not be listed", "error", err)
	}
	for _, volume := range stored {
		if !volume.disk || !ownDisk(volume.name) || volume.created.IsZero() || now.Sub(volume.created) < staleAfter {
			continue
		}
		// Only a disk whose microVM is gone, or ended and removed with it
		// here, is removed: one whose microVM runs, or may, is kept.
		owner := volume.name[:strings.LastIndexByte(volume.name, '-')]
		status, err := store.status(ctx, owner)
		if err == nil && slices.Contains(endedStates, status) {
			err = store.destroy(ctx, owner)
		} else if err == nil {
			continue
		}
		if err != nil && !gone(err) {
			log.Warn("a leftover microVM could not be read or removed", "name", owner, "error", err)
			continue
		}
		if err := store.remove(ctx, volume.name); err != nil && !gone(err) {
			log.Warn("a leftover disk could not be removed", "volume", volume.name, "error", err)
		}
	}
	locks, err := os.ReadDir(filepath.Join(volumes, ".locks"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Warn("the volumes' name locks could not be listed", "error", err)
	}
	for _, lock := range locks {
		name, ok := strings.CutSuffix(lock.Name(), ".lock")
		if !ok || !ownDisk(name) {
			continue
		}
		if err := removeVolumeLock(volumes, name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			log.Warn("a volume's name lock could not be removed", "volume", name, "error", err)
		}
	}
}

// removeVolumeLock removes the runtime's name lock of the volume name,
// which is never used again: only while holding it, so no one creates the
// volume meanwhile, and only when no storage of the volume remains.
func removeVolumeLock(volumes, name string) error {
	path := filepath.Join(volumes, ".locks", name+".lock")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return err
	}
	// Held deletable, so it can be removed while held.
	file, err := base.OpenDeletable(path)
	if err != nil {
		return err
	}
	held, err := base.TryLockWholeFile(file, false)
	if held == nil {
		file.Close()
		return err
	}
	defer held.Release()
	if _, err := os.Lstat(filepath.Join(volumes, name)); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return os.Remove(path)
}
