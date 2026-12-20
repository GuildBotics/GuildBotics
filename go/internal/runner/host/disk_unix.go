//go:build linux || darwin

package host

import (
	"time"

	"golang.org/x/sys/unix"

	"guildbotics/go/internal/runner/ci"
)

func sampleDisk(home string) *ci.Disk {
	var s unix.Statfs_t
	if unix.Statfs(home, &s) != nil || s.Bsize <= 0 || s.Bfree > s.Blocks {
		return nil
	}
	size := uint64(s.Bsize)
	return &ci.Disk{Total: uint64(s.Blocks) * size, Used: uint64(s.Blocks-s.Bfree) * size, Available: uint64(max(0, int64(s.Bavail))) * size, MeasuredAt: time.Now().UTC()}
}
