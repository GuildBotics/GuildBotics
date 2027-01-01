//go:build unix

package base

import (
	"errors"
	"io/fs"
	"os"

	"golang.org/x/sys/unix"
)

// Remove removes the file name under d; a link there is removed, not followed.
func (d *Dir) Remove(name string) error {
	path, err := d.child("remove", name)
	if err != nil {
		return err
	}
	if err := unix.Unlinkat(int(d.file.Fd()), name, 0); err != nil {
		return &fs.PathError{Op: "remove", Path: path, Err: err}
	}
	return nil
}

// RemoveDir removes the empty directory name under d.
func (d *Dir) RemoveDir(name string) error {
	path, err := d.child("remove", name)
	if err != nil {
		return err
	}
	if err := unix.Unlinkat(int(d.file.Fd()), name, unix.AT_REMOVEDIR); err != nil {
		return &fs.PathError{Op: "remove", Path: path, Err: err}
	}
	return nil
}

// removeTree removes name under d and what is in it, following no link. What
// another process removes meanwhile is removed.
func (d *Dir) removeTree(name string, writable bool) error {
	mode, err := d.Lstat(name)
	if err != nil {
		return err
	}
	if !mode.IsDir() {
		return d.Remove(name)
	}
	dir, err := d.OpenDir(name)
	if err != nil {
		if d.RemoveDir(name) == nil { // an empty one need not be readable
			return nil
		}
		return err
	}
	if writable && mode.Perm()&0o700 != 0o700 {
		_ = dir.file.Chmod(0o700)
	}
	entries, err := dir.ReadDir()
	for _, entry := range entries {
		if failed := dir.removeTree(entry.Name(), writable); !errors.Is(failed, fs.ErrNotExist) {
			err = errors.Join(err, failed)
		}
	}
	if err = errors.Join(err, dir.Close()); err != nil {
		return err
	}
	return d.RemoveDir(name)
}

// renameTo renames from under d to to under target, replacing what to names.
func (d *Dir) renameTo(from string, target *Dir, to string) error {
	path, err := d.child("rename", from)
	if err != nil {
		return err
	}
	renamed, err := target.child("rename", to)
	if err != nil {
		return err
	}
	if err := unix.Renameat(int(d.file.Fd()), from, int(target.file.Fd()), to); err != nil {
		return &os.LinkError{Op: "rename", Old: path, New: renamed, Err: err}
	}
	return nil
}

// Link creates a hard link to source in the open directory.
func (d *Dir) Link(source, name string) error {
	path, err := d.child("link", name)
	if err != nil {
		return err
	}
	if err := unix.Linkat(unix.AT_FDCWD, source, int(d.file.Fd()), name, 0); err != nil {
		return &os.LinkError{Op: "link", Old: source, New: path, Err: err}
	}
	return nil
}
