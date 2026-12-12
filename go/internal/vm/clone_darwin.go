package vm

import (
	"os"
	"time"

	msb "github.com/superradcompany/microsandbox/sdk/go"
	"golang.org/x/sys/unix"
)

const snapshotLayout = "managed"
const cloneSuffix = ".raw"

func (r root) source(path string, _ *msb.ImageConfig) msb.SandboxOption {
	return func(c *msb.SandboxConfig) {
		msb.WithImage(r.image)(c)
		msb.WithRootDisk(msb.RootDisk.Disk(path, msb.RootDiskImageOptions{Format: "raw", Fstype: r.fstype}))(c)
	}
}

// cloneFile copies src to dst, a new file, sharing its blocks.
func cloneFile(src, dst string) error {
	if err := unix.Clonefile(src, dst, unix.CLONE_NOFOLLOW); err != nil {
		return err
	}
	// The sweep needs the clone's own age.
	now := time.Now()
	return os.Chtimes(dst, now, now)
}
