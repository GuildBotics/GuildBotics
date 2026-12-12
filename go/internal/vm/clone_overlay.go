//go:build !darwin

package vm

import (
	"os"
	"path/filepath"
	"strings"

	msb "github.com/superradcompany/microsandbox/sdk/go"
)

const snapshotLayout = "flat"
const cloneSuffix = ".qcow2"

// A standalone disk resolves its qcow2 backing file. The OCI upper disk
// requires an explicit chain that the Go SDK cannot supply.
func (r root) source(path string, config *msb.ImageConfig) msb.SandboxOption {
	return func(c *msb.SandboxConfig) {
		msb.WithImageDisk(path, r.fstype)(c)
		// A standalone disk gets no OCI defaults. Literal Exec calls use
		// the image's environment and user, never its entrypoint or CMD.
		env := make(map[string]string, len(config.Env))
		for _, pair := range config.Env {
			if key, value, ok := strings.Cut(pair, "="); ok {
				env[key] = value
			}
		}
		msb.WithEnv(env)(c)
		msb.WithUser(config.User)(c)
	}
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
	_, err = CreateOverlay(dst, filepath.ToSlash(backing), uint64(info.Size()))
	return err
}
