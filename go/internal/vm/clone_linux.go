package vm

import (
	"os"

	"golang.org/x/sys/unix"
)

// cloneFile copies src to dst, a new file, sharing its blocks.
func cloneFile(src, dst string) (err error) {
	from, err := os.Open(src)
	if err != nil {
		return err
	}
	defer from.Close()
	to, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if closed := to.Close(); err == nil {
			err = closed
		}
		if err != nil {
			os.Remove(dst)
		}
	}()
	return unix.IoctlFileClone(int(to.Fd()), int(from.Fd()))
}
