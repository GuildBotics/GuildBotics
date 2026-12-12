//go:build unix

package hubcli

import (
	"fmt"
	"os"
	"syscall"
)

func fileEpisode(info os.FileInfo) string {
	stat := info.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("%d:%d:%d", stat.Dev, stat.Ino, info.ModTime().UnixMilli())
}
