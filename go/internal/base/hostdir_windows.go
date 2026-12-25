package base

import (
	"io/fs"
	"os"

	"golang.org/x/sys/windows"
)

// Remove removes the file name under d; a reparse point there is removed,
// not followed. The held d cannot be replaced meanwhile.
func (d *Dir) Remove(name string) error { return d.remove(name, windows.DeleteFile) }

// RemoveDir removes the empty directory name under d.
func (d *Dir) RemoveDir(name string) error { return d.remove(name, windows.RemoveDirectory) }

func (d *Dir) remove(name string, remove func(*uint16) error) error {
	path, err := d.child("remove", name)
	if err != nil {
		return err
	}
	utf16, err := windows.UTF16PtrFromString(path)
	if err == nil {
		err = remove(utf16)
	}
	if err != nil {
		return &fs.PathError{Op: "remove", Path: path, Err: err}
	}
	return nil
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
	source, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return &os.LinkError{Op: "rename", Old: path, New: renamed, Err: err}
	}
	destination, err := windows.UTF16PtrFromString(renamed)
	if err == nil {
		err = windows.MoveFileEx(source, destination, windows.MOVEFILE_REPLACE_EXISTING)
	}
	if err != nil {
		return &os.LinkError{Op: "rename", Old: path, New: renamed, Err: err}
	}
	return nil
}
