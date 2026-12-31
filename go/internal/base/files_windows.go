package base

import (
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// CheckGitDirectory checks the working directory, not files beneath it.
// Git for Windows can open long files but cannot chdir into long paths.
func CheckGitDirectory(path string) error {
	name, err := windows.UTF16FromString(path)
	if err != nil {
		return err
	}
	if len(name) > windows.MAX_PATH {
		return &os.PathError{Op: "chdir", Path: path, Err: windows.ERROR_FILENAME_EXCED_RANGE}
	}
	return nil
}

// replaceFile renames from to to, replacing it. Windows refuses to replace a
// file while another reads it, so a refusal is tried again for a second. That
// of a directory, which holds an open file, is not known to end.
func replaceFile(from, to string) error {
	if info, err := os.Lstat(from); err != nil || info.IsDir() {
		return os.Rename(from, to)
	}
	for wait := time.Millisecond; ; wait *= 2 {
		err := os.Rename(from, to)
		if wait > time.Second || !errors.Is(err, windows.ERROR_ACCESS_DENIED) && !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
			return err
		}
		time.Sleep(wait)
	}
}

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

// RequestFile is deleted by the kernel even when the server crashes.
func RequestFile(dir, prefix string) (*os.File, error) {
	path := filepath.Join(dir, prefix+rand.Text())
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE|windows.DELETE, 0, nil, windows.CREATE_NEW, windows.FILE_FLAG_DELETE_ON_CLOSE|windows.FILE_ATTRIBUTE_TEMPORARY, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}

// PrivateDirectory replaces inherited access even for an existing Hub root.
// Files and directories below it inherit the same three full-control entries.
func PrivateDirectory(path string) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		return err
	}
	acl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	attr := windows.SecurityAttributes{SecurityDescriptor: sd}
	attr.Length = uint32(unsafe.Sizeof(attr))
	if err = windows.CreateDirectory(name, &attr); !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return err
	}
	// Set the DACL on the opened directory, never through a junction.
	h, info, err := openNoFollow(path, windows.WRITE_DAC|windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, windows.OPEN_EXISTING, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return windows.ERROR_DIRECTORY
	}
	return windows.SetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil)
}
