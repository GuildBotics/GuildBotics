package vm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"guildbotics/go/internal/base"

	msb "github.com/superradcompany/microsandbox/sdk/go"
)

// Mount is what a microVM finds at Guest: the host directory Host, a named
// disk Volume that the next microVM finds as this one left it, or a private
// directory of its own.
type Mount struct {
	Guest    string
	Host     string
	Readonly bool
	// QuotaMiB is the write budget of a bound directory, or the capacity of
	// a private or named disk. Without it, a bind has the runtime's default
	// budget and a private directory is in memory.
	QuotaMiB uint32
	// Volume is the runtime's name of a disk that outlives the microVM.
	Volume string
	// VolumePool lets the machine use another disk with the same quota when Volume is held.
	VolumePool bool
}

const (
	// ScratchMiB is the size of a private directory in memory.
	ScratchMiB = 64
	// tmpMiB is the size of the disk every microVM has at /tmp.
	tmpMiB = 4096
)

// tmpDisk is the name of the microVM's /tmp disk, which goes with it.
func tmpDisk(vm string) string { return vm + "-0" }

// mounts are the volumes of the microVM vm: its /tmp disk and list, whose
// private disks are named after vm and their place in list.
func mounts(vm string, list []Mount, scratchMiB uint32) map[string]msb.MountConfig {
	volumes := map[string]msb.MountConfig{
		"/tmp": msb.Mount.NamedWith(tmpDisk(vm), msb.MountOptions{},
			msb.NamedVolumeOptions{Mode: "create", Kind: "disk", SizeMiB: tmpMiB}),
	}
	for i, mount := range list {
		volumes[mount.Guest] = volume(mount, scratchMiB, vm+"-"+strconv.Itoa(i+1))
	}
	return volumes
}

// volume reuses or creates the named disk, binds the host directory, creates
// a private disk of the capacity asked for, or makes an empty directory in
// memory.
func volume(m Mount, scratchMiB uint32, disk string) msb.MountConfig {
	options := msb.MountOptions{Readonly: m.Readonly}
	switch {
	case m.Volume != "":
		return msb.Mount.NamedWith(m.Volume, options,
			msb.NamedVolumeOptions{Mode: "ensure-exists", Kind: "disk", SizeMiB: m.QuotaMiB})
	case m.Host != "":
		options.QuotaMiB = m.QuotaMiB
		return msb.Mount.Bind(m.Host, options)
	case m.QuotaMiB != 0:
		return msb.Mount.NamedWith(disk, options,
			msb.NamedVolumeOptions{Mode: "create", Kind: "disk", SizeMiB: m.QuotaMiB})
	}
	return msb.Mount.Tmpfs(msb.TmpfsOptions{SizeMiB: scratchMiB, Readonly: m.Readonly})
}

// diskPoll is how often a held disk is tried again.
const diskPoll = 100 * time.Millisecond

// holdDisks holds the named disks of list for the microVM vm until release
// is called, waiting for those that other microVMs hold: a disk attaches to
// one microVM at a time, whichever process of this device started it.
func (r *Runtime) holdDisks(ctx context.Context, vm string, list []Mount) (release func(), err error) {
	var held []*base.FileLock
	free := func() {
		for _, lock := range held {
			lock.Release()
		}
	}
	defer func() {
		if err != nil {
			free()
		}
	}()
	take := func(name string) (bool, error) {
		lock, err := base.TryLock(filepath.Join(r.home, "held-disks", name+".lock"))
		if lock == nil {
			return false, err
		}
		if err := r.takeOver(ctx, lock.File(), vm); err != nil {
			lock.Release()
			return false, err
		}
		held = append(held, lock)
		return true, nil
	}
	var names []string
	for _, m := range list {
		if m.Volume != "" && !m.VolumePool {
			names = append(names, m.Volume)
		}
	}
	// Taking them in one order keeps two microVMs from waiting on each other.
	slices.Sort(names)
	for _, name := range slices.Compact(names) {
		for {
			taken, err := take(name)
			if err != nil {
				return nil, err
			}
			if taken {
				break
			}
			select {
			case <-time.After(diskPoll):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
	for i := range list {
		m := &list[i]
		if m.Volume == "" || !m.VolumePool {
			continue
		}
		root := m.Volume
		for n := 2; ; n++ {
			taken, err := take(m.Volume)
			if err != nil && !errors.Is(err, errLeft) {
				return nil, err
			}
			if taken {
				break
			}
			m.Volume = root + "-" + strconv.Itoa(n)
		}
	}
	return free, nil
}

// errLeft is a disk that a microVM of an ended process may still have.
var errLeft = errors.New("the microVM left on the disk could not be removed")

// takeOver records in a disk's lock file that vm holds it, once the microVM
// recorded before is gone: one whose process ended without removing it may
// still have the disk attached.
func (r *Runtime) takeOver(ctx context.Context, file *os.File, vm string) error {
	before, err := io.ReadAll(file)
	if err != nil {
		return err
	}
	if len(before) > 0 {
		if err := r.bootStorage().destroy(ctx, string(before)); err != nil && !gone(err) {
			return fmt.Errorf("%w: %w", errLeft, err)
		}
	}
	if err := file.Truncate(0); err != nil {
		return err
	}
	_, err = file.WriteAt([]byte(vm), 0)
	return err
}
