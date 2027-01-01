package base

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"syscall"
)

// Area is a directory whose files GuildBotics alone manages: the .guildbotics
// of a workspace or of the identity root. The directory itself may be reached
// through links, such as one kept on another disk. Below it every operation
// goes through the directories it opened and refuses a link, whether it leads
// inside, outside or nowhere: a PathProblem of kind PathManagedLink. Only
// what does not exist is fs.ErrNotExist.
//
// Its operations take absolute paths, which have to lead under the area by
// their spelling.
type Area string

// WorkspaceArea is the area of a workspace, or of the identity root.
func WorkspaceArea(root string) Area { return Area(filepath.Join(root, ".guildbotics")) }

// errOutside refuses a path that does not lead under the area.
var errOutside = errors.New("outside the managed directory")

// errLinkNowhere is what a link to a missing target opens as. It is not
// fs.ErrNotExist, which callers take for a file not made yet.
var errLinkNowhere = errors.New("the link leads nowhere")

// spelled are the clean path's names under the area when it is spelled below
// it.
func (a Area) spelled(path string) ([]string, bool) {
	root := filepath.Clean(string(a))
	if !within(path, root) {
		return nil, false
	}
	return components(path[len(root):]), true
}

// aliased is spelled for a path that names the area's own directory in
// another way, such as with its links resolved.
func (a Area) aliased(path string) ([]string, bool, error) {
	root, err := ResolvedPath(string(a))
	if err != nil {
		return nil, false, err
	}
	at := rootOf(path)
	names := components(path)
	for i, name := range names {
		at = joinName(at, name)
		resolved, err := ResolvedPath(at)
		if err != nil {
			return nil, false, err
		}
		if resolved == root {
			return names[i+1:], true, nil
		}
	}
	return nil, false, nil
}

// areaOf is the first of areas path leads under, and its names there; false
// when it leads under none. How a path is spelled goes first: one spelled
// under an area is that area's, whatever a link in it leads to.
func areaOf(path string, areas ...Area) (Area, []string, bool, error) {
	if !filepath.IsAbs(path) || slices.Contains(components(path), "..") {
		return "", nil, false, &PathProblem{Kind: PathInvalid, Path: path}
	}
	path = filepath.Clean(path)
	for _, area := range areas {
		if names, ok := area.spelled(path); ok {
			return area, names, true, nil
		}
	}
	for _, area := range areas {
		if names, ok, err := area.aliased(path); err != nil || ok {
			return area, names, ok, err
		}
	}
	return "", nil, false, nil
}

func (a Area) names(path string) ([]string, error) {
	_, names, ok, err := areaOf(path, a)
	if err == nil && !ok {
		err = unavailable(path, errOutside)
	}
	return names, err
}

// IsManagedLink is whether err refused a link below an area.
func IsManagedLink(err error) bool {
	problem, ok := errors.AsType[*PathProblem](err)
	return ok && problem.Kind == PathManagedLink
}

// openRoot opens the area where its links lead. A missing one is made with
// create, but not where a link leads: its disk may not be mounted. What is
// missing is looked up and made in the directory opened above it.
func (a Area) openRoot(create bool) (*Dir, error) {
	at := filepath.Clean(string(a))
	var missing []string
	real, err := Canonicalize(at)
	for errors.Is(err, fs.ErrNotExist) && at != filepath.Dir(at) {
		missing = append(missing, filepath.Base(at))
		at = filepath.Dir(at)
		real, err = Canonicalize(at)
	}
	var dir *Dir
	if err == nil {
		dir, err = openRoot(real)
	}
	if err != nil {
		return nil, unavailable(string(a), err)
	}
	for _, name := range slices.Backward(missing) {
		at = filepath.Join(at, name)
		next, err := dir.enter(name, create, 0o777)
		if err != nil {
			switch mode, lstat := dir.Lstat(name); {
			case lstat == nil && mode&fs.ModeSymlink != 0:
				err = unavailable(at, errLinkNowhere)
			case errors.Is(err, fs.ErrNotExist):
				err = &fs.PathError{Op: "open", Path: string(a), Err: fs.ErrNotExist}
			default:
				err = unavailable(at, err)
			}
		}
		_ = dir.Close()
		if err != nil {
			return nil, err
		}
		dir = next
	}
	return dir, nil
}

// problem is why the last of names did not open in dir.
func (a Area) problem(dir *Dir, names []string, err error) error {
	if _, told := errors.AsType[*PathProblem](err); told {
		return err
	}
	path := filepath.Join(append([]string{string(a)}, names...)...)
	mode, lstat := dir.Lstat(names[len(names)-1])
	switch {
	case lstat == nil && mode&fs.ModeSymlink != 0, errors.Is(err, syscall.ELOOP):
		return &PathProblem{Kind: PathManagedLink, Path: path}
	case errors.Is(err, fs.ErrNotExist):
		return &fs.PathError{Op: "open", Path: path, Err: fs.ErrNotExist}
	case errors.Is(err, fs.ErrExist):
		return &fs.PathError{Op: "open", Path: path, Err: fs.ErrExist}
	}
	return unavailable(path, err)
}

// directory opens the directory names lead to, making the missing ones with
// create.
func (a Area) directory(names []string, create bool, perm fs.FileMode) (*Dir, error) {
	dir, err := a.openRoot(create)
	if err != nil {
		return nil, err
	}
	for i, name := range names {
		next, err := dir.enter(name, create, perm)
		if err != nil {
			err = a.problem(dir, names[:i+1], err)
		}
		_ = dir.Close()
		if err != nil {
			return nil, err
		}
		dir = next
	}
	return dir, nil
}

// in runs apply on the opened directory of path and its name there. What
// apply fails with is told as path's problem.
func (a Area) in(path string, create bool, apply func(dir *Dir, name string) error) error {
	names, err := a.names(path)
	if err != nil {
		return err
	}
	if len(names) == 0 {
		return &PathProblem{Kind: PathInvalid, Path: path}
	}
	dir, err := a.directory(names[:len(names)-1], create, 0o777)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	if err := apply(dir, names[len(names)-1]); err != nil {
		return a.problem(dir, names, err)
	}
	return nil
}

// refuseLink fails when name is a link: replacing or removing it would leave
// what it leads to, which its owner meant the name to be.
func refuseLink(dir *Dir, name string) (fs.FileMode, error) {
	mode, err := dir.Lstat(name)
	if err == nil && mode&fs.ModeSymlink != 0 {
		err = syscall.ELOOP
	}
	return mode, err
}

// OpenFile opens the regular file at path as os.OpenFile does, os.O_CREATE
// also making its directories.
func (a Area) OpenFile(path string, flag int, perm fs.FileMode) (*os.File, error) {
	var file *os.File
	err := a.in(path, flag&os.O_CREATE != 0, func(dir *Dir, name string) error {
		opened, err := dir.OpenFile(name, flag|readFlags, perm)
		if err != nil {
			return err
		}
		if info, err := opened.Stat(); err != nil || !info.Mode().IsRegular() {
			return errors.Join(cmpError(err, errNotRegular), opened.Close())
		}
		file = opened
		return nil
	})
	return file, err
}

func cmpError(err, otherwise error) error {
	if err != nil {
		return err
	}
	return otherwise
}

// Open opens the regular file at path to read.
func (a Area) Open(path string) (*os.File, error) { return a.OpenFile(path, os.O_RDONLY, 0) }

// Read reads the regular file at path.
func (a Area) Read(path string) ([]byte, error) {
	file, err := a.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(file)
}

// ReadIfPresent is Read; false when there is no such file.
func (a Area) ReadIfPresent(path string) ([]byte, bool, error) {
	data, err := a.Read(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	return data, err == nil, err
}

// ReadDir lists the directory at path by name, a link in it as a link.
func (a Area) ReadDir(path string) ([]os.DirEntry, error) {
	names, err := a.names(path)
	if err != nil {
		return nil, err
	}
	dir, err := a.directory(names, false, 0)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	return dir.ReadDir()
}

// Mode is the type and permissions of what is at path, told without opening
// it.
func (a Area) Mode(path string) (fs.FileMode, error) {
	var mode fs.FileMode
	err := a.in(path, false, func(dir *Dir, name string) (err error) {
		mode, err = refuseLink(dir, name)
		return err
	})
	return mode, err
}

// Stat is what is at path, which has to be readable.
func (a Area) Stat(path string) (fs.FileInfo, error) {
	var info fs.FileInfo
	err := a.in(path, false, func(dir *Dir, name string) error {
		mode, err := refuseLink(dir, name)
		if err != nil {
			return err
		}
		var file *os.File
		if mode.IsDir() {
			var opened *Dir
			if opened, err = dir.OpenDir(name); err == nil {
				file = opened.file
			}
		} else {
			file, err = dir.OpenRead(name)
		}
		if err != nil {
			return err
		}
		defer file.Close()
		info, err = file.Stat()
		return err
	})
	return info, err
}

// IsFile is whether path is a regular file; a link in the way is none.
func (a Area) IsFile(path string) bool {
	info, err := a.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// MkdirAll makes the directory at path and its missing parents.
func (a Area) MkdirAll(path string, perm fs.FileMode) error {
	names, err := a.names(path)
	if err != nil {
		return err
	}
	dir, err := a.directory(names, true, perm)
	if err != nil {
		return err
	}
	return dir.Close()
}

// Write is AtomicWrite of the file at path.
func (a Area) Write(path string, data []byte) error { return a.write(path, data, nil) }

// WriteMode is AtomicWriteMode of the file at path.
func (a Area) WriteMode(path string, data []byte, mode fs.FileMode) error {
	return a.write(path, data, &mode)
}

func (a Area) write(path string, data []byte, mode *fs.FileMode) error {
	return a.in(path, true, func(dir *Dir, name string) error {
		return dir.write(name, data, mode)
	})
}

// WriteMode atomically replaces a file in the open directory.
func (dir *Dir) WriteMode(name string, data []byte, mode fs.FileMode) error {
	return dir.write(name, data, &mode)
}

func (dir *Dir) write(name string, data []byte, mode *fs.FileMode) error {
	if _, err := refuseLink(dir, name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	temporary := name + "." + randomName() + ".tmp"
	file, err := dir.OpenFile(temporary, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err = fill(file, data, mode); err == nil {
		err = dir.Rename(temporary, name)
	}
	if err != nil {
		_ = dir.Remove(temporary)
	}
	return err
}

// Remove removes the file or the empty directory at path.
func (a Area) Remove(path string) error {
	return a.in(path, false, func(dir *Dir, name string) error {
		mode, err := refuseLink(dir, name)
		if err != nil {
			return err
		}
		if mode.IsDir() {
			return dir.RemoveDir(name)
		}
		return dir.Remove(name)
	})
}

// RemoveAll removes what is at path, the links in it without following them.
// It has to exist.
func (a Area) RemoveAll(path string) error {
	return a.in(path, false, func(dir *Dir, name string) error {
		if _, err := refuseLink(dir, name); err != nil {
			return err
		}
		return dir.removeTree(name, false)
	})
}

// Rename moves what is at from to to, making to's directories.
func (a Area) Rename(from, to string) error {
	return a.in(to, true, func(target *Dir, name string) error {
		if _, err := refuseLink(target, name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return a.in(from, false, func(source *Dir, old string) error {
			if _, err := refuseLink(source, old); err != nil {
				return err
			}
			return source.renameTo(old, target, name)
		})
	})
}

// TryLock is the lock on the file at path if no one holds it now, creating
// the file (0600) and its directories; nil when another holder has it.
// Contenders lock the same file, as no link leads to another.
func (a Area) TryLock(path string) (*FileLock, error) {
	file, err := a.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	lock, err := TryLockFile(file)
	if lock == nil {
		_ = file.Close()
	}
	return lock, err
}
