//go:build unix

package workspace

import (
	"os"
	"syscall"
)

// Allocated is the bytes path takes on its disk: a sparse image's holes
// take none.
func Allocated(path string) (uint64, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return 0, err
	}
	return uint64(info.Sys().(*syscall.Stat_t).Blocks) * 512, nil
}
