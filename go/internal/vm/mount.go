package vm

import (
	"context"
	"slices"
	"strconv"
	"strings"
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

// ownDisks are the disks of volumes that are the microVM vm's own, which go
// with it: those named after it.
func ownDisks(vm string, volumes map[string]msb.MountConfig) []string {
	var names []string
	for _, v := range volumes {
		if v.Kind() != msb.MountKindNamed {
			continue
		}
		if index, ok := strings.CutPrefix(v.Named, vm+"-"); ok {
			if _, err := strconv.ParseUint(index, 10, 32); err == nil {
				names = append(names, v.Named)
			}
		}
	}
	slices.Sort(names)
	return names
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
		if m.Volume != "" {
			names = append(names, m.Volume)
		}
	}
	// Taking them in one order keeps two microVMs from waiting on each other.
	slices.Sort(names)
	names = slices.Compact(names)
	var held []string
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
			if disks.held == nil {
				disks.held = map[string]chan struct{}{}
			}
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
	return release, nil
}
