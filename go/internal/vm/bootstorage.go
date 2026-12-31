package vm

import (
	"context"
	"maps"
	"slices"

	msb "github.com/superradcompany/microsandbox/sdk/go"
)

type bootStorage struct {
	create     func(context.Context, string, ...msb.SandboxOption) (*msb.Sandbox, error)
	createDisk func(context.Context, string, uint32) (string, error)
	destroy    func(context.Context, string) error
	removeDisk func(context.Context, string) error
}

var sdkBootStorage = bootStorage{msb.CreateSandbox, createDisk, sdkVolumes.destroy, msb.RemoveVolume}

func (r *Runtime) bootStorage() bootStorage {
	if r.storage != nil {
		return *r.storage
	}
	return sdkBootStorage
}

// createSandbox provisions the disks before the SDK reserves the sandbox.
// Its failed startup rollback otherwise removes logs with any volumes
// created as part of the sandbox.
func (m *Machine) createSandbox(ctx context.Context, mounts map[string]msb.MountConfig, options ...msb.SandboxOption) (*msb.Sandbox, error) {
	storage := m.runtime.bootStorage()
	for _, guest := range slices.Sorted(maps.Keys(mounts)) {
		mount := mounts[guest]
		if mount.Kind() != msb.MountKindNamed || mount.NamedMode == "" || mount.NamedMode == "existing" {
			continue
		}
		_, err := storage.createDisk(ctx, mount.Named, mount.SizeMiB)
		if mount.NamedMode == "create" {
			if err != nil {
				return nil, err
			}
			m.disks = append(m.disks, mount.Named)
			mount.NamedMode = "ensure-exists"
			mounts[guest] = mount
		} else if err != nil && !msb.IsKind(err, msb.ErrVolumeAlreadyExists) {
			return nil, err
		}
	}
	options = append(options, msb.WithEphemeral(false), msb.WithMounts(mounts))
	sandbox, err := storage.create(ctx, m.name, options...)
	m.removeFailedSandbox = err != nil && !msb.IsKind(err, msb.ErrSandboxAlreadyExists)
	return sandbox, err
}
