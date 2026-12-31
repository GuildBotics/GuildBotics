//go:build unix

package base

import (
	"errors"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

func CheckGitDirectory(string) error { return nil }

// replaceFile renames from to to, replacing it.
func replaceFile(from, to string) error { return os.Rename(from, to) }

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

// OpenDeletable opens path to read: an open file never stops its removal.
func OpenDeletable(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|readFlags, 0)
}

// Touch sets the open file's modification time to t.
func Touch(file *os.File, t time.Time) error {
	tv := unix.NsecToTimeval(t.UnixNano())
	return unix.Futimes(int(file.Fd()), []unix.Timeval{tv, tv})
}

// ProtectNewFiles keeps every file and directory this process and its
// children create from being writable by other accounts, whatever umask
// they inherited (Ubuntu's 0002 would make them group-writable).
func ProtectNewFiles() {
	unix.Umask(unix.Umask(0o022) | 0o022)
}

// RequestFile lives only until its last descriptor is closed.
func RequestFile(dir, prefix string) (*os.File, error) {
	f, err := os.CreateTemp(dir, prefix+"*")
	if err != nil {
		return nil, err
	}
	if err = os.Remove(f.Name()); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// PrivateDirectory leaves Unix permissions to the existing directory creators.
func PrivateDirectory(string) error { return nil }
