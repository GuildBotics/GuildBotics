package base

import (
	"os"

	"golang.org/x/sys/windows"
)

// Remove removes the file, the link or the empty directory name under d; a
// junction there is removed, not followed. The held d cannot be replaced
// meanwhile, so its path is as good as its handle.
func (d *Dir) Remove(name string) error {
	path, err := d.child("remove", name)
	if err != nil {
		return err
	}
	return os.Remove(path)
}

// RemoveDir removes the empty directory name under d.
func (d *Dir) RemoveDir(name string) error { return d.Remove(name) }

// removeTree removes name under d and what is in it, following no junction.
func (d *Dir) removeTree(name string) error {
	path, err := d.child("remove", name)
	if err != nil {
		return err
	}
	return os.RemoveAll(path)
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

// Link creates a hard link to source in the open directory.
func (d *Dir) Link(source, name string) error {
	path, err := d.child("link", name)
	if err != nil {
		return err
	}
	if err := os.Link(source, path); err != nil {
		return &os.LinkError{Op: "link", Old: source, New: path, Err: err}
	}
	return nil
}
