package base

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
)

// Names of the host's own files are checked as the Python version checks
// them (guildbotics/utils/safe_paths.py): spelled without "..", and reached
// without following a link at any component. Paths come in absolute, or
// starting at ~: the entry resolves a relative one against its working
// directory before passing it down.

// PathProblemKind is why a host path is not used.
type PathProblemKind int

const (
	// PathInvalid is not a plain absolute name: it climbs with "..", holds
	// a NUL, or is relative.
	PathInvalid PathProblemKind = iota + 1
	// PathLink has a component that is a link.
	PathLink
	// PathManagedLink is a link below an Area, whose files are never links.
	PathManagedLink
	// PathMissing does not exist, where it has to.
	PathMissing
	// PathUnavailable has a component that cannot be inspected, or is not a
	// directory.
	PathUnavailable
)

// PathProblem is why the host path Path is not used.
type PathProblem struct {
	Kind PathProblemKind
	Path string
	Err  error // what made it unavailable
}

// Text is what is wrong with the path, and for a managed file what to do
// about it, in language.
func (p *PathProblem) Text(language string) string {
	switch p.Kind {
	case PathInvalid:
		return p.Path + " is not a valid path"
	case PathLink:
		return p.Path + " passes through a link"
	case PathManagedLink:
		return T(language, "safe_paths.managed_link", "path", p.Path)
	case PathMissing:
		return p.Path + " does not exist"
	}
	return p.Path + " cannot be inspected: " + p.Err.Error()
}

func (p *PathProblem) Error() string { return p.Text("") }

func (p *PathProblem) Unwrap() error { return p.Err }

func unavailable(path string, err error) *PathProblem {
	return &PathProblem{Kind: PathUnavailable, Path: path, Err: err}
}

// errRelative refuses a relative path where only the entry knows the
// working directory it is relative to.
var errRelative = errors.New("not an absolute path")

// errNotRegular refuses what is not a regular file.
var errNotRegular = errors.New("expected a regular file")

func isSeparator(c rune) bool { return os.IsPathSeparator(uint8(c)) && c < 0x80 }

// components are the names of path after its volume and root.
func components(path string) []string {
	return strings.FieldsFunc(path[len(filepath.VolumeName(path)):], isSeparator)
}

// ExpandHome expands a leading ~ to home; a path without one, or an empty
// home, leaves the path as it is.
func ExpandHome(path, home string) string {
	if home == "" {
		return path
	}
	if path == "~" {
		return home
	}
	if len(path) > 1 && path[0] == '~' && isSeparator(rune(path[1])) {
		// Not filepath.Join: it would resolve a "..", which callers refuse.
		return strings.TrimRightFunc(home, isSeparator) + string(filepath.Separator) + path[2:]
	}
	return path
}

// NormalizePath expands ~ to home and spells the name plainly, without
// touching the file system. The links the OS itself puts at the top (/tmp,
// /var, /etc on macOS) are spelled as what they name.
func NormalizePath(path, home string) (string, error) {
	expanded := ExpandHome(path, home)
	if strings.IndexByte(expanded, 0) >= 0 || !filepath.IsAbs(expanded) || slices.Contains(components(expanded), "..") {
		return "", &PathProblem{Kind: PathInvalid, Path: expanded}
	}
	plain := filepath.Clean(expanded)
	if runtime.GOOS == "darwin" {
		for _, alias := range []string{"/tmp", "/var", "/etc"} {
			if plain == alias || strings.HasPrefix(plain, alias+"/") {
				return "/private" + plain, nil
			}
		}
	}
	return plain, nil
}

// rootOf is the volume and root a normalized path starts at.
func rootOf(path string) string {
	return filepath.VolumeName(path) + string(filepath.Separator)
}

// HostDirectory is the normalized name of a directory whose every
// component opens as a directory without following a link. With missing,
// the name may end in components that do not exist yet.
func HostDirectory(path string, missing bool) (string, error) {
	path, err := NormalizePath(path, "")
	if err != nil {
		return "", err
	}
	checked := rootOf(path)
	for i, name := range append([]string{""}, components(path)...) {
		if i > 0 {
			checked = filepath.Join(checked, name)
		}
		info, err := os.Lstat(checked)
		switch {
		case errors.Is(err, fs.ErrNotExist) && missing:
			return path, nil
		case errors.Is(err, fs.ErrNotExist):
			return "", &PathProblem{Kind: PathMissing, Path: path}
		case err != nil:
			return "", unavailable(path, err)
		case info.Mode()&fs.ModeSymlink != 0:
			return "", &PathProblem{Kind: PathLink, Path: path}
		case !info.IsDir():
			return "", unavailable(path, syscall.ENOTDIR)
		}
		// Opening it refuses one its owner cannot read, as the Python
		// version does.
		if err := probeDirectory(checked); err != nil {
			return "", unavailable(path, err)
		}
	}
	return path, nil
}

// SamePath is whether two plain absolute paths, which may not exist, are one
// name to the OS: Windows does not tell its cases apart.
func SamePath(a, b string) bool {
	rel, err := filepath.Rel(a, b)
	return err == nil && rel == "."
}

// DiskName is the plain path of an existing directory, reached through no link,
// with each name as the disk spells it. One it cannot look up stays as given.
func DiskName(path string) string {
	resolve := Canonicalize
	if runtime.GOOS == "windows" {
		// Canonicalize answers the long spelling there, without mapped drives.
		resolve = filepath.EvalSymlinks
	}
	if named, err := resolve(path); err == nil {
		return named
	}
	return path
}

// MovedPath is where moves puts the directory a record names path, or empty.
// Records can hold one directory in several cases; the exact name goes first.
func MovedPath(moves map[string]string, path string) string {
	if to := moves[path]; to != "" {
		return to
	}
	for from, to := range moves {
		if SamePath(from, path) {
			return to
		}
	}
	return ""
}

// PathWithin is whether the plain absolute path is root or below it, by its
// spelling or by the directory it opens: a case-insensitive volume, a mount
// or a link gives one directory several names. Either may not exist yet.
func PathWithin(path, root string) bool {
	rootInfo, rootErr := os.Stat(root)
	for {
		if path == root {
			return true
		}
		// What a link leads to has parents of its own.
		if real, err := filepath.EvalSymlinks(path); err == nil && real != path && PathWithin(real, root) {
			return true
		}
		if info, err := os.Stat(path); err == nil && rootErr == nil && os.SameFile(info, rootInfo) {
			return true
		}
		parent := filepath.Dir(path)
		if parent == path {
			return false
		}
		path = parent
	}
}

// Dir is an open directory, reached without following links, under which
// names are opened without following a link at their last component either.
type Dir struct {
	file *os.File
	path string
}

// Path is the name the directory was reached by.
func (d *Dir) Path() string { return d.path }

// File is the open directory, to lock or read.
func (d *Dir) File() *os.File { return d.file }

// Close closes the directory.
func (d *Dir) Close() error { return d.file.Close() }

// child is the name of an entry of d, which must be a single plain name.
func (d *Dir) child(op, name string) (string, error) {
	path := filepath.Join(d.path, name)
	if name == "" || name == "." || name == ".." || strings.ContainsFunc(name, isSeparator) ||
		strings.IndexByte(name, 0) >= 0 {
		return "", &fs.PathError{Op: op, Path: path, Err: fs.ErrInvalid}
	}
	return path, nil
}

// OpenHostDirectory reaches, or with create makes, a directory through held
// parents, opening none of its components through a link.
func OpenHostDirectory(path string, create bool) (*Dir, error) {
	return openHostDirectory(path, create, 0o777)
}

// MakeHostDirectory opens a directory without following links, creating
// missing components with the supplied permissions.
func MakeHostDirectory(path string, perm fs.FileMode) (*Dir, error) {
	return openHostDirectory(path, true, perm)
}

func openHostDirectory(path string, create bool, perm fs.FileMode) (*Dir, error) {
	path, err := NormalizePath(path, "")
	if err != nil {
		return nil, err
	}
	dir, err := openRoot(rootOf(path))
	if err != nil {
		return nil, unavailable(path, err)
	}
	for _, name := range components(path) {
		next, err := dir.enter(name, create, perm)
		if err != nil {
			problem := dir.problem(name, err)
			_ = dir.Close()
			return nil, problem
		}
		_ = dir.Close()
		dir = next
	}
	return dir, nil
}

// enter is OpenDir, with create making the directory first where it is
// missing.
func (d *Dir) enter(name string, create bool, perm fs.FileMode) (*Dir, error) {
	if create {
		if err := d.Mkdir(name, perm); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
	}
	return d.OpenDir(name)
}

// problem is why name under d did not open, err being what opening it
// answered.
func (d *Dir) problem(name string, err error) *PathProblem {
	path := filepath.Join(d.path, name)
	if mode, e := d.Lstat(name); e == nil && mode&fs.ModeSymlink != 0 {
		return &PathProblem{Kind: PathLink, Path: path, Err: err}
	}
	return unavailable(path, err)
}

// OpenRegular opens the regular file name under d for reading, refusing a
// link, and anything else, without blocking on it.
func (d *Dir) OpenRegular(name string) (*os.File, error) {
	path := filepath.Join(d.path, name)
	mode, err := d.Lstat(name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, err
	case err != nil:
		return nil, unavailable(path, err)
	case mode&fs.ModeSymlink != 0:
		return nil, &PathProblem{Kind: PathLink, Path: path}
	case !mode.IsRegular():
		return nil, unavailable(path, errNotRegular)
	}
	file, err := d.OpenRead(name)
	if err != nil {
		return nil, unavailable(path, err)
	}
	if info, err := file.Stat(); err != nil || !info.Mode().IsRegular() {
		file.Close()
		if err == nil {
			err = errNotRegular
		}
		return nil, unavailable(path, err)
	}
	return file, nil
}

// ReadHostFileIfPresent reads a regular host file without following a link
// at its name or any parent; false when it or a parent does not exist.
func ReadHostFileIfPresent(path string) ([]byte, bool, error) {
	path, err := NormalizePath(path, "")
	if err != nil {
		return nil, false, err
	}
	parent, name := filepath.Dir(path), filepath.Base(path)
	if parent == path {
		return nil, false, &PathProblem{Kind: PathInvalid, Path: path}
	}
	dir, err := OpenHostDirectory(parent, false)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer dir.Close()
	file, err := dir.OpenRegular(name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, false, nil
	case err != nil:
		return nil, false, err
	}
	defer file.Close()
	data, err := io.ReadAll(file)
	if err != nil {
		return nil, false, unavailable(path, err)
	}
	return data, true, nil
}
