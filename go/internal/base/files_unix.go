//go:build unix

package base

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// tryLockFile takes flock: the lock belongs to the open file description,
// so two opens in one process contend as two processes do.
func tryLockFile(file *os.File) (bool, error) {
	return tryLockWholeFile(file, false)
}

func tryLockWholeFile(file *os.File, shared bool) (bool, error) {
	how := unix.LOCK_EX
	if shared {
		how = unix.LOCK_SH
	}
	for {
		err := unix.Flock(int(file.Fd()), how|unix.LOCK_NB)
		switch {
		case err == nil:
			return true, nil
		case errors.Is(err, unix.EINTR):
			continue
		case errors.Is(err, unix.EWOULDBLOCK):
			return false, nil
		}
		return false, &os.PathError{Op: "flock", Path: file.Name(), Err: err}
	}
}

// lockShared waits for a shared lock on the whole file.
func lockShared(file *os.File) error {
	for {
		err := unix.Flock(int(file.Fd()), unix.LOCK_SH)
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

func unlockFile(file *os.File, _ bool) error {
	return unix.Flock(int(file.Fd()), unix.LOCK_UN)
}

// openDeletable opens path to read: an open file never stops its removal.
func openDeletable(path string) (*os.File, error) { return os.Open(path) }
