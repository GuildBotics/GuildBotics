//go:build unix

package observability

import (
	"io/fs"
	"syscall"
)

// fileID is the device and inode of the file info describes.
func fileID(info fs.FileInfo) (device, inode uint64) {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		return uint64(stat.Dev), stat.Ino
	}
	return 0, 0
}
