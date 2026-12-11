//go:build unix

package workspace

import (
	"path/filepath"
	"syscall"
	"testing"
)

// specialFiles are a link to target and a FIFO in dir, with what they are.
func specialFiles(t *testing.T, dir, target string) [][2]string {
	link, fifo := filepath.Join(dir, "link"), filepath.Join(dir, "fifo")
	must(t, syscall.Symlink(target, link))
	must(t, syscall.Mkfifo(fifo, 0o644))
	return [][2]string{{"a link", link}, {"a FIFO", fifo}}
}
