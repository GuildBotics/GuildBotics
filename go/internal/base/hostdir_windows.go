package base

import (
	"io/fs"
	"os"

	"golang.org/x/sys/windows"
)

// Remove removes the file name under d; a reparse point there is removed,
// not followed. The held d cannot be replaced meanwhile.
func (d *Dir) Remove(name string) error {
	path, err := d.child("remove", name)
	if err != nil {
		return err
	}
	utf16, err := windows.UTF16PtrFromString(path)
	if err == nil {
		err = windows.DeleteFile(utf16)
	}
	if err != nil {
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
	source, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return &os.LinkError{Op: "rename", Old: path, New: target, Err: err}
	}
	destination, err := windows.UTF16PtrFromString(target)
	if err == nil {
		err = windows.MoveFileEx(source, destination, windows.MOVEFILE_REPLACE_EXISTING)
	}
	if err != nil {
		return &os.LinkError{Op: "rename", Old: path, New: target, Err: err}
	}
	return nil
}
