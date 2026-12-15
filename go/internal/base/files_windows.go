package base

import (
	"errors"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

// The whole range LockFileEx takes for a whole-file lock.
const wholeFile = ^uint32(0)

// tryLockFile locks only the reserved first byte, which a holder leaves
// free, so contenders can read what it records after it.
func tryLockFile(file *os.File) (bool, error) {
	return tryLockRange(file, windows.LOCKFILE_EXCLUSIVE_LOCK, 1, 0)
}

func tryLockWholeFile(file *os.File, shared bool) (bool, error) {
	var flags uint32
	if !shared {
		flags = windows.LOCKFILE_EXCLUSIVE_LOCK
	}
	return tryLockRange(file, flags, wholeFile, wholeFile)
}

func tryLockRange(file *os.File, flags, low, high uint32) (bool, error) {
	err := windows.LockFileEx(windows.Handle(file.Fd()), flags|windows.LOCKFILE_FAIL_IMMEDIATELY,
		0, low, high, new(windows.Overlapped))
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, windows.ERROR_LOCK_VIOLATION):
		return false, nil
	}
	return false, &os.PathError{Op: "LockFileEx", Path: file.Name(), Err: err}
}

// lockShared waits for a shared lock on the whole file.
func lockShared(file *os.File) error {
	return windows.LockFileEx(windows.Handle(file.Fd()), 0, 0, wholeFile, wholeFile, new(windows.Overlapped))
}

// unlockFile releases the range the lock took.
func unlockFile(file *os.File, firstByte bool) error {
	low, high := wholeFile, wholeFile
	if firstByte {
		low, high = 1, 0
	}
	return windows.UnlockFileEx(windows.Handle(file.Fd()), 0, low, high, new(windows.Overlapped))
}

// OpenDeletable opens path to read, sharing deletion as Rust's File::open
// does, so this process may remove the file while it holds it open.
func OpenDeletable(path string) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(handle), path), nil
}

// Touch sets the open file's modification time to t.
func Touch(file *os.File, t time.Time) error {
	ft := windows.NsecToFiletime(t.UnixNano())
	return windows.SetFileTime(windows.Handle(file.Fd()), nil, nil, &ft)
}

// ProtectNewFiles does nothing on Windows, where new files take their
// parent's access control list rather than a umask.
func ProtectNewFiles() {}
