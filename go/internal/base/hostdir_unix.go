//go:build unix

package base

import (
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

// Rename renames from to to, both names under d, replacing what to names.
func (d *Dir) Rename(from, to string) error {
	path, err := d.child("rename", from)
	if err != nil {
		return err
	}
	target, err := d.child("rename", to)
	if err != nil {
		return err
	}
	fd := int(d.file.Fd())
	if err := unix.Renameat(fd, from, fd, to); err != nil {
		return &os.LinkError{Op: "rename", Old: path, New: target, Err: err}
	}
	return nil
}
