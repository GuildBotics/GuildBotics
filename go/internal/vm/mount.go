package vm

import msb "github.com/superradcompany/microsandbox/sdk/go"

// Mount is what a microVM finds at Guest: the host directory Host, or a
// private scratch directory of its own when Host is empty.
type Mount struct {
	Guest    string
	Host     string
	Readonly bool
}

const (
	// scratchMiB is the size of a private scratch directory.
	scratchMiB = 64
	// tmpMiB is the size of the disk every microVM has at /tmp.
	tmpMiB = 4096
)

// tmpDisk is the name of the microVM's /tmp disk, which goes with it.
func tmpDisk(vm string) string { return vm + "-0" }

// mounts are the volumes of the microVM vm: its /tmp disk and list.
func mounts(vm string, list []Mount) map[string]msb.MountConfig {
	volumes := map[string]msb.MountConfig{
		"/tmp": msb.Mount.NamedWith(tmpDisk(vm), msb.MountOptions{},
			msb.NamedVolumeOptions{Mode: "create", Kind: "disk", SizeMiB: tmpMiB}),
	}
	for _, mount := range list {
		if mount.Host != "" {
			volumes[mount.Guest] = msb.Mount.Bind(mount.Host, msb.MountOptions{Readonly: mount.Readonly})
		} else {
			volumes[mount.Guest] = msb.Mount.Tmpfs(msb.TmpfsOptions{SizeMiB: scratchMiB, Readonly: mount.Readonly})
		}
	}
	return volumes
}
