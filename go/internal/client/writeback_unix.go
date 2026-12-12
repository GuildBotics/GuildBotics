//go:build unix

package client

import (
	"os"
	"syscall"
)

func writebackIdentity(info os.FileInfo) *[2]uint64 {
	stat := info.Sys().(*syscall.Stat_t)
	return &[2]uint64{uint64(stat.Dev), uint64(stat.Ino)}
}
