package vm

import (
	"context"
	"slices"
	"strconv"
	"sync"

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

// disks are the named disks microVMs of this process hold: a disk attaches
// to one microVM at a time, and a microVM keeps it until it has stopped.
var disks struct {
	sync.Mutex
	held map[string]chan struct{}
}

// holdDisks waits until no other microVM of this process holds the named
// disks of list, and holds them until release is called.
func holdDisks(ctx context.Context, list []Mount) (release func(), err error) {
	var names []string
	for _, m := range list {
		if m.Volume != "" && !m.VolumePool {
			names = append(names, m.Volume)
		}
	}
	// Taking them in one order keeps two microVMs from waiting on each other.
	slices.Sort(names)
	names = slices.Compact(names)
	var held []string
	disks.Lock()
	if disks.held == nil {
		disks.held = map[string]chan struct{}{}
	}
	disks.Unlock()
	release = func() {
		disks.Lock()
		defer disks.Unlock()
		for _, name := range held {
			close(disks.held[name])
			delete(disks.held, name)
		}
	}
	for _, name := range names {
		for {
			disks.Lock()
			holder, taken := disks.held[name]
			if !taken {
				disks.held[name] = make(chan struct{})
				held = append(held, name)
			}
			disks.Unlock()
			if !taken {
				break
			}
			select {
			case <-holder:
			case <-ctx.Done():
				release()
				return nil, ctx.Err()
			}
		}
	}
	disks.Lock()
	for i := range list {
		m := &list[i]
		if m.Volume == "" || !m.VolumePool {
			continue
		}
		root := m.Volume
		for n := 2; disks.held[m.Volume] != nil; n++ {
			m.Volume = root + "-" + strconv.Itoa(n)
		}
		disks.held[m.Volume] = make(chan struct{})
		held = append(held, m.Volume)
	}
	disks.Unlock()
	return release, nil
}
