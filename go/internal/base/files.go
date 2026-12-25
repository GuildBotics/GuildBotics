package base

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

// SharedRecordSchemaVersion is the generation of every shared record this
// version writes.
const SharedRecordSchemaVersion = 7

// SharedWriteTimeout is how long a writer of a workspace's shared files
// waits for another one.
const SharedWriteTimeout = 30 * time.Second

// lockPoll is how often a waiting holder tries the lock again.
const lockPoll = 10 * time.Millisecond

// LockTimeoutError is what HoldLock returns when the lock stays held.
type LockTimeoutError struct{ Path string }

func (e *LockTimeoutError) Error() string {
	return "Timed out waiting for the advisory lock at " + e.Path + "."
}

// FileLock is an advisory lock on a file, held until Release: another
// process, or another holder in this one, waits for it. On Windows only the
// file's first byte is locked, so contenders can read what the holder
// records after it.
type FileLock struct {
	file      *os.File
	firstByte bool // locked by TryLockFile, not the whole file
}

// File is the locked file, for a holder that records itself in it.
func (l *FileLock) File() *os.File { return l.file }

// Release unlocks, then closes the file. A child being spawned can still
// hold a copy of the open file description before close-on-exec runs:
// closing ours alone would leave the lock held until that copy is closed.
func (l *FileLock) Release() {
	_ = unlockFile(l.file, l.firstByte)
	_ = l.file.Close()
}

// TryLock is the lock at path if no one holds it now, creating the file
// (0600) and its directories; nil when another holder has it.
func TryLock(path string) (*FileLock, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	lock, err := TryLockFile(file)
	if lock == nil {
		_ = file.Close()
	}
	return lock, err
}

// tryLockIn is TryLock of the file name under root, a directory that may
// itself be reached through links, such as one kept on another disk. No link
// below it is followed, and the file has to be a regular one: contenders
// then lock the same file, and nothing is made outside root.
func tryLockIn(root, name string) (*FileLock, error) {
	dir, err := openLockRoot(root)
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	for _, parent := range components(filepath.Dir(name)) {
		next, err := dir.enter(parent, true)
		if err != nil {
			return nil, dir.problem(parent, err)
		}
		_ = dir.Close()
		dir = next
	}
	leaf := filepath.Base(name)
	file, err := dir.OpenFile(leaf, os.O_RDWR|os.O_CREATE|readFlags, 0o600)
	if err != nil {
		return nil, dir.problem(leaf, err)
	}
	var lock *FileLock
	info, err := file.Stat()
	switch {
	case err != nil:
	case !info.Mode().IsRegular():
		err = unavailable(file.Name(), errNotRegular)
	default:
		lock, err = TryLockFile(file)
	}
	if lock == nil {
		_ = file.Close()
	}
	return lock, err
}

// openLockRoot opens root where its links lead. A missing one is made, but
// not where a link leads: its disk may not be mounted.
func openLockRoot(root string) (*Dir, error) {
	real, err := Canonicalize(root)
	if errors.Is(err, fs.ErrNotExist) {
		dir, refused := OpenHostDirectory(root, true)
		if problem, ok := errors.AsType[*PathProblem](refused); ok && problem.Kind == PathLink {
			// The link is allowed; what it leads to is missing.
			return nil, unavailable(root, err)
		}
		return dir, refused
	}
	if err != nil {
		return nil, unavailable(root, err)
	}
	dir, err := openRoot(real)
	if err != nil {
		return nil, unavailable(root, err)
	}
	return dir, nil
}

// TryLockFile locks an open file without reopening any name; nil when
// another holder has it, the file then staying the caller's.
func TryLockFile(file *os.File) (*FileLock, error) {
	locked, err := tryLockFile(file)
	if !locked || err != nil {
		return nil, err
	}
	return &FileLock{file, true}, nil
}

// TryLockWholeFile locks the whole open file, shared or exclusive; nil when
// another holder has it, the file then staying the caller's.
func TryLockWholeFile(file *os.File, shared bool) (*FileLock, error) {
	locked, err := tryLockWholeFile(file, shared)
	if !locked || err != nil {
		return nil, err
	}
	return &FileLock{file, false}, nil
}

// HoldLock waits up to timeout for the lock at path.
func HoldLock(path string, timeout time.Duration) (*FileLock, error) {
	return waitLock(path, timeout, func() (*FileLock, error) { return TryLock(path) })
}

// HoldLockIn waits up to timeout for the lock on the file name under root,
// creating it and its directories. Only root itself may be reached through
// links: a PathProblem is anything else in the way.
func HoldLockIn(root, name string, timeout time.Duration) (*FileLock, error) {
	return waitLock(filepath.Join(root, name), timeout, func() (*FileLock, error) { return tryLockIn(root, name) })
}

func waitLock(path string, timeout time.Duration, try func() (*FileLock, error)) (*FileLock, error) {
	deadline := time.Now().Add(timeout)
	for {
		lock, err := try()
		if err != nil || lock != nil {
			return lock, err
		}
		if !time.Now().Before(deadline) {
			return nil, &LockTimeoutError{path}
		}
		time.Sleep(lockPoll)
	}
}

// AtomicWrite replaces path with data so that a reader never sees part of
// it. The file is 0600, as the temporary file it was written to.
func AtomicWrite(path string, data []byte) error {
	return atomicWrite(path, data, nil)
}

// AtomicWriteMode is AtomicWrite, the file having the Unix mode from the
// moment it replaces path. Windows has no such mode.
func AtomicWriteMode(path string, data []byte, mode fs.FileMode) error {
	return atomicWrite(path, data, &mode)
}

func atomicWrite(path string, data []byte, mode *fs.FileMode) error {
	parent := filepath.Dir(path)
	if err := os.MkdirAll(parent, 0o777); err != nil {
		return err
	}
	file, err := os.CreateTemp(parent, filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	renamed := false
	defer func() {
		if !renamed {
			_ = file.Close()
			_ = os.Remove(file.Name())
		}
	}()
	if _, err := file.Write(data); err != nil {
		return err
	}
	if mode != nil && runtime.GOOS != "windows" {
		if err := file.Chmod(*mode); err != nil {
			return err
		}
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return err
	}
	renamed = true
	return nil
}

// ReadRegular reads the regular file at path, through links. Anything else is
// refused, a FIFO without waiting for its writer. The file is opened as
// deletable, so a reader never stops a writer replacing it.
func ReadRegular(path string) ([]byte, error) {
	file, err := OpenDeletable(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, &fs.PathError{Op: "read", Path: path, Err: errNotRegular}
	}
	return io.ReadAll(file)
}

// ReadIfPresent is ReadRegular; false when there is no such file.
func ReadIfPresent(path string) ([]byte, bool, error) {
	data, err := ReadRegular(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	return data, err == nil, err
}
