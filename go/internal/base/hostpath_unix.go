//go:build unix

package base

import (
	"io/fs"
	"os"

	"golang.org/x/sys/unix"
)

// readFlags keep a read from blocking on what turns out not to be a file.
const readFlags = unix.O_NONBLOCK

// probeDirectory opens path as a directory without following a link.
func probeDirectory(path string) error {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_DIRECTORY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return &fs.PathError{Op: "open", Path: path, Err: err}
	}
	return unix.Close(fd)
}

func openRoot(root string) (*Dir, error) {
	fd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: root, Err: err}
	}
	return &Dir{os.NewFile(uintptr(fd), root), root}, nil
}

// OpenDir opens the directory name under d, refusing a link.
func (d *Dir) OpenDir(name string) (*Dir, error) {
	path, err := d.child("open", name)
	if err != nil {
		return nil, err
	}
	fd, err := unix.Openat(int(d.file.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	return &Dir{os.NewFile(uintptr(fd), path), path}, nil
}

// Mkdir makes the directory name under d.
func (d *Dir) Mkdir(name string, perm fs.FileMode) error {
	path, err := d.child("mkdir", name)
	if err != nil {
		return err
	}
	if err := unix.Mkdirat(int(d.file.Fd()), name, uint32(perm.Perm())); err != nil {
		return &fs.PathError{Op: "mkdir", Path: path, Err: err}
	}
	return nil
}

// Lstat is the type and permissions of name under d, not following a link.
func (d *Dir) Lstat(name string) (fs.FileMode, error) {
	path, err := d.child("lstat", name)
	if err != nil {
		return 0, err
	}
	var st unix.Stat_t
	if err := unix.Fstatat(int(d.file.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return 0, &fs.PathError{Op: "lstat", Path: path, Err: err}
	}
	mode := fs.FileMode(st.Mode & 0o777)
	switch uint32(st.Mode) & unix.S_IFMT {
	case unix.S_IFDIR:
		mode |= fs.ModeDir
	case unix.S_IFLNK:
		mode |= fs.ModeSymlink
	case unix.S_IFIFO:
		mode |= fs.ModeNamedPipe
	case unix.S_IFSOCK:
		mode |= fs.ModeSocket
	case unix.S_IFCHR:
		mode |= fs.ModeDevice | fs.ModeCharDevice
	case unix.S_IFBLK:
		mode |= fs.ModeDevice
	}
	return mode, nil
}

// OpenFile opens name under d as os.OpenFile does, refusing a link.
func (d *Dir) OpenFile(name string, flag int, perm fs.FileMode) (*os.File, error) {
	path, err := d.child("open", name)
	if err != nil {
		return nil, err
	}
	fd, err := unix.Openat(int(d.file.Fd()), name, flag|unix.O_NOFOLLOW|unix.O_CLOEXEC, uint32(perm.Perm()))
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(fd), path), nil
}
