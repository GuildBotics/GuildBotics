package base

import (
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/windows"
)

// readFlags: Windows opens a pipe only by its own namespace.
const readFlags = 0

// probeDirectory: a directory's owner opens it regardless of its ACL's
// read bits, so there is nothing more to try.
func probeDirectory(string) error { return nil }

// openNoFollow opens path itself, not what a reparse point at it names, and
// refuses a reparse point, sharing the access share gives.
func openNoFollow(path string, access, share, disposition, attrs uint32) (windows.Handle, *windows.ByHandleFileInformation, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return windows.InvalidHandle, nil, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	handle, err := windows.CreateFile(name, access, share, nil, disposition,
		attrs|windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return windows.InvalidHandle, nil, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		_ = windows.CloseHandle(handle)
		return windows.InvalidHandle, nil, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		_ = windows.CloseHandle(handle)
		return windows.InvalidHandle, nil, &fs.PathError{Op: "open", Path: path, Err: syscall.ELOOP}
	}
	return handle, &info, nil
}

// openDirectory opens the directory at path. Its handle shares no delete
// access, so a held directory cannot be renamed or replaced under its
// children.
func openDirectory(path string) (*Dir, error) {
	handle, info, err := openNoFollow(path, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
		windows.OPEN_EXISTING, 0)
	if err != nil {
		return nil, err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		_ = windows.CloseHandle(handle)
		return nil, &fs.PathError{Op: "open", Path: path, Err: syscall.ENOTDIR}
	}
	return &Dir{os.NewFile(uintptr(handle), path), path}, nil
}

func openRoot(root string) (*Dir, error) { return openDirectory(root) }

// OpenDir opens the directory name under d, refusing a reparse point.
func (d *Dir) OpenDir(name string) (*Dir, error) {
	path, err := d.child("open", name)
	if err != nil {
		return nil, err
	}
	return openDirectory(path)
}

// Mkdir makes the directory name under d.
func (d *Dir) Mkdir(name string, _ fs.FileMode) error {
	path, err := d.child("mkdir", name)
	if err != nil {
		return err
	}
	utf16, err := windows.UTF16PtrFromString(path)
	if err == nil {
		err = windows.CreateDirectory(utf16, nil)
	}
	if err != nil {
		return &fs.PathError{Op: "mkdir", Path: path, Err: err}
	}
	return nil
}

// Lstat is the type and permissions of name under d, not following a
// reparse point. Any that leads elsewhere, such as a junction, is a link.
func (d *Dir) Lstat(name string) (fs.FileMode, error) {
	path, err := d.child("lstat", name)
	if err != nil {
		return 0, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return 0, err
	}
	mode := info.Mode()
	if mode&fs.ModeIrregular != 0 {
		mode = mode&^fs.ModeIrregular | fs.ModeSymlink
	}
	return mode, nil
}

// OpenFile opens name under d as os.OpenFile does, refusing a reparse point.
func (d *Dir) OpenFile(name string, flag int, _ fs.FileMode) (*os.File, error) {
	path, err := d.child("open", name)
	if err != nil {
		return nil, err
	}
	var access uint32
	switch flag & (os.O_RDONLY | os.O_WRONLY | os.O_RDWR) {
	case os.O_RDONLY:
		access = windows.GENERIC_READ
	case os.O_WRONLY:
		access = windows.GENERIC_WRITE
	default:
		access = windows.GENERIC_READ | windows.GENERIC_WRITE
	}
	if flag&os.O_APPEND != 0 {
		access = access&^windows.GENERIC_WRITE | windows.FILE_APPEND_DATA | windows.SYNCHRONIZE
	}
	disposition := uint32(windows.OPEN_EXISTING)
	switch {
	case flag&(os.O_CREATE|os.O_EXCL) == os.O_CREATE|os.O_EXCL:
		disposition = windows.CREATE_NEW
	case flag&(os.O_CREATE|os.O_TRUNC) == os.O_CREATE|os.O_TRUNC:
		disposition = windows.CREATE_ALWAYS
	case flag&os.O_CREATE != 0:
		disposition = windows.OPEN_ALWAYS
	case flag&os.O_TRUNC != 0:
		disposition = windows.TRUNCATE_EXISTING
	}
	// As Rust's File::open, a file stays removable while it is open.
	share := uint32(windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE)
	handle, _, err := openNoFollow(path, access, share, disposition, windows.FILE_ATTRIBUTE_NORMAL)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(handle), path), nil
}

// Canonicalize is the path with every link resolved, as Rust's
// fs::canonicalize spells it: the \\?\ form GetFinalPathNameByHandleW gives.
func Canonicalize(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", &fs.PathError{Op: "realpath", Path: path, Err: errRelative}
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", &fs.PathError{Op: "realpath", Path: path, Err: err}
	}
	handle, err := windows.CreateFile(name, 0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return "", &fs.PathError{Op: "realpath", Path: path, Err: err}
	}
	defer windows.CloseHandle(handle)
	buffer := make([]uint16, windows.MAX_PATH)
	for {
		// Flags 0: VOLUME_NAME_DOS, FILE_NAME_NORMALIZED.
		n, err := windows.GetFinalPathNameByHandle(handle, &buffer[0], uint32(len(buffer)), 0)
		if err != nil {
			return "", &fs.PathError{Op: "realpath", Path: path, Err: err}
		}
		if int(n) < len(buffer) {
			return windows.UTF16ToString(buffer[:n]), nil
		}
		buffer = make([]uint16, n)
	}
}
