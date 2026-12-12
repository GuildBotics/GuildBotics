//go:build !darwin

package vm

import (
	"os"
	"path/filepath"

	"guildbotics/go/internal/qcow2"

	msb "github.com/superradcompany/microsandbox/sdk/go"
)

const snapshotLayout = "flat"
const cloneSuffix = ".qcow2"

// A standalone disk resolves its qcow2 backing file. The OCI upper disk
// requires an explicit chain that the Go SDK cannot supply.
func (r root) source(path string) msb.SandboxOption {
	return msb.WithImageDisk(path, r.fstype)
}

func cloneFile(src, dst string) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	backing, err := filepath.Rel(filepath.Dir(dst), src)
	if err != nil {
		return err
	}
	_, err = qcow2.Create(dst, filepath.ToSlash(backing), uint64(info.Size()))
	return err
}
