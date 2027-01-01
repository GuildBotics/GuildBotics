package base

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

// Shared files (a root's .guildbotics/config and .guildbotics/state) are
// written only under that root's lock, the identity root's first. The locks
// are explicit values, never held implicitly by a goroutine.

// SharedWriteBusyError is lock contention: not an I/O error, as the API
// answers it with 503 config_busy.
type SharedWriteBusyError struct{ Path string }

func (e *SharedWriteBusyError) Error() string { return "Another writer holds " + e.Path }

// Status is the HTTP status the API answers it with: 503.
func (e *SharedWriteBusyError) Status() int { return 503 }

// Code is the API error code, whose sentence is app_api.errors.config_busy.
func (e *SharedWriteBusyError) Code() string { return "config_busy" }

// SharedWriteLock is a root's lock under its .guildbotics, beside its
// device-local files.
var SharedWriteLock = filepath.Join("local", "run", "shared-write.lock")

func holdSharedWrite(root string, timeout time.Duration) (*FileLock, error) {
	lock, err := WorkspaceArea(root).HoldLock(filepath.Join(root, ".guildbotics", SharedWriteLock), timeout)
	if held, ok := errors.AsType[*LockTimeoutError](err); ok {
		return nil, &SharedWriteBusyError{held.Path}
	}
	return lock, err
}

// errTooManyLinks ends a resolution that keeps meeting links.
var errTooManyLinks = errors.New("too many symbolic links")

// ResolvedPath is the absolute path with the links of its existing
// ancestors resolved, even when the leaf, or a link's target, does not
// exist yet.
func ResolvedPath(path string) (string, error) {
	return resolveLinks(path, 0)
}

func resolveLinks(path string, links int) (string, error) {
	if links > 40 {
		return "", &fs.PathError{Op: "resolve", Path: path, Err: errTooManyLinks}
	}
	if !filepath.IsAbs(path) {
		return "", &fs.PathError{Op: "resolve", Path: path, Err: errRelative}
	}
	resolved := rootOf(path)
	for _, name := range components(path) {
		switch name {
		case ".":
			continue
		case "..":
			resolved = parentOf(resolved)
			continue
		}
		resolved = joinName(resolved, name)
		info, err := os.Lstat(resolved)
		switch {
		case err == nil && info.Mode()&fs.ModeSymlink != 0:
			// Canonicalize keeps the file system's errors (a target
			// "file/.."); only a dangling target is followed by hand.
			real, err := Canonicalize(resolved)
			if err == nil {
				resolved = real
				continue
			}
			if !errors.Is(err, fs.ErrNotExist) {
				return "", err
			}
			target, err := os.Readlink(resolved)
			if err != nil {
				return "", err
			}
			if !filepath.IsAbs(target) {
				target = joinName(parentOf(resolved), target)
			}
			if resolved, err = resolveLinks(target, links+1); err != nil {
				return "", err
			}
		case err != nil && !errors.Is(err, fs.ErrNotExist):
			return "", err
		}
	}
	return resolved, nil
}

// joinName appends name to dir as it is, unlike filepath.Join, which
// would resolve a "..".
func joinName(dir, name string) string {
	if strings.HasSuffix(dir, string(filepath.Separator)) {
		return dir + name
	}
	return dir + string(filepath.Separator) + name
}

// parentOf is the path without its last name; the root's parent is itself.
func parentOf(path string) string {
	root := rootOf(path)
	i := strings.LastIndexFunc(path, isSeparator)
	if i < len(root) {
		return root
	}
	return path[:i]
}

// within is whether base is path or one of its ancestors, name by name.
func within(path, base string) bool {
	prefix := base
	if !strings.HasSuffix(prefix, string(filepath.Separator)) {
		prefix += string(filepath.Separator)
	}
	return path == base || strings.HasPrefix(path, prefix)
}

// sharedNames is whether names under a .guildbotics are of a shared file, one
// under config or state, and not a device-local one.
func sharedNames(names []string) bool {
	return len(names) > 0 && (names[0] == "config" || names[0] == "state")
}

// IdentityLock holds the identity root's lock; only it acquires a
// workspace's.
type IdentityLock struct {
	root  string
	roots []string // root, and as it was named
	lock  *FileLock
}

// AcquireIdentityLock waits up to timeout for the identity root's lock.
func AcquireIdentityLock(root string, timeout time.Duration) (*IdentityLock, error) {
	resolved, err := ResolvedPath(root)
	if err != nil {
		return nil, err
	}
	lock, err := holdSharedWrite(root, timeout)
	if err != nil {
		return nil, err
	}
	return &IdentityLock{root: resolved, roots: []string{resolved, root}, lock: lock}, nil
}

// Release drops the identity root's lock, after any workspace's.
func (l *IdentityLock) Release() { l.lock.Release() }

// Writer writes under the identity root's lock only.
func (l *IdentityLock) Writer() *Writer { return &Writer{roots: l.roots} }

// Workspace waits up to timeout for the workspace root's lock too. A
// workspace whose root is the identity's reuses the held lock.
func (l *IdentityLock) Workspace(root string, timeout time.Duration) (*WorkspaceLock, error) {
	resolved, err := ResolvedPath(root)
	if err != nil {
		return nil, err
	}
	workspace := &WorkspaceLock{roots: append([]string{resolved, root}, l.roots...)}
	// The disk's name of a network share keeps the case it was given.
	if !SamePath(DiskName(resolved), DiskName(l.root)) {
		if workspace.lock, err = holdSharedWrite(root, timeout); err != nil {
			return nil, err
		}
	}
	return workspace, nil
}

// WorkspaceLock holds a workspace root's lock beside its identity's.
type WorkspaceLock struct {
	roots []string // the workspace's and the identity's, as resolved and as named
	lock  *FileLock
}

// Release drops the workspace root's lock; the identity's stays held.
func (l *WorkspaceLock) Release() {
	if l.lock != nil {
		l.lock.Release()
	}
}

// Writer writes under both locks.
func (l *WorkspaceLock) Writer() *Writer {
	return &Writer{roots: l.roots}
}

// Writer is a write capability, lent for the time a lock is held. Helpers
// within a larger operation reuse it. It changes files only through their
// Area.
type Writer struct {
	roots    []string
	unlocked bool // set for a writer of non-shared files
}

// Check refuses a path the writer may not replace or remove: a shared one
// when it holds no lock, one outside the roots it holds, and one a link is on
// the way to or at.
func (w *Writer) Check(path string) error {
	area, err := w.area(path)
	if err != nil {
		return err
	}
	if _, err = area.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// area is the area of path, which has to be the writer's and spelled plainly.
func (w *Writer) area(path string) (Area, error) {
	if path != filepath.Clean(path) {
		return "", &PathProblem{Kind: PathInvalid, Path: path}
	}
	area, names, found, err := areaOf(path, areasOf(w.roots...)...)
	switch {
	case err != nil:
		return "", err
	case !found:
		return "", errors.New("write lies outside the held roots")
	case w.unlocked && sharedNames(names):
		return "", errors.New("a shared path requires a held lock")
	}
	return area, nil
}

// areasOf are the areas of roots, leaving out an empty one.
func areasOf(roots ...string) []Area {
	var areas []Area
	for _, root := range roots {
		if root != "" {
			areas = append(areas, WorkspaceArea(root))
		}
	}
	return areas
}

// WriteBytes replaces path with data.
func (w *Writer) WriteBytes(path string, data []byte) error {
	area, err := w.area(path)
	if err != nil {
		return err
	}
	return area.Write(path, data)
}

// WriteMode is WriteBytes, the file having the Unix mode.
func (w *Writer) WriteMode(path string, data []byte, mode fs.FileMode) error {
	area, err := w.area(path)
	if err != nil {
		return err
	}
	return area.WriteMode(path, data, mode)
}

// WriteText replaces path with text.
func (w *Writer) WriteText(path, text string) error {
	return w.WriteBytes(path, []byte(text))
}

// WriteJSON replaces path with value as a shared record.
func (w *Writer) WriteJSON(path string, value any) error {
	text, err := DumpSharedJSON(value)
	if err != nil {
		return err
	}
	return w.WriteText(path, text)
}

// Delete removes the file or empty directory at path, if there is one.
func (w *Writer) Delete(path string) error {
	area, err := w.area(path)
	if err != nil {
		return err
	}
	if err := area.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// RemoveTree removes a dedicated directory without following the links in
// it. The directory has to exist, and not be a link.
func (w *Writer) RemoveTree(path string) error {
	area, err := w.area(path)
	if err != nil {
		return err
	}
	return area.RemoveAll(path)
}

// Rename moves what is at from to to, both the writer's.
func (w *Writer) Rename(from, to string) error {
	area, err := w.area(to)
	if err != nil {
		return err
	}
	return area.Rename(from, to)
}

// AppendText appends text to path, creating it and its directories.
func (w *Writer) AppendText(path, text string) error {
	area, err := w.area(path)
	if err != nil {
		return err
	}
	file, err := area.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o666)
	if err != nil {
		return err
	}
	_, err = file.WriteString(text)
	return errors.Join(err, file.Close())
}

// UpdateText rewrites path with what apply answers for its text (nil when
// there is no file): nil removes the file, and the same text leaves it as
// it is. It answers what apply did.
func (w *Writer) UpdateText(path string, apply func(current *string) (*string, error)) (*string, error) {
	area, err := w.area(path)
	if err != nil {
		return nil, err
	}
	data, present, err := area.ReadIfPresent(path)
	if err != nil {
		return nil, err
	}
	var current *string
	if present {
		if !utf8.Valid(data) {
			return nil, &fs.PathError{Op: "read", Path: path, Err: errors.New("invalid utf-8 sequence")}
		}
		text := string(data)
		current = &text
	}
	updated, err := apply(current)
	if err != nil {
		return nil, err
	}
	switch {
	case updated == nil:
		err = w.Delete(path)
	case current == nil || *updated != *current:
		err = w.WriteText(path, *updated)
	}
	if err != nil {
		return nil, err
	}
	return updated, nil
}

// UpdateJSON is UpdateText of a shared record: apply gets the current value
// and whether there is one, and answers the new one and whether to keep it.
func (w *Writer) UpdateJSON(path string, apply func(current any, present bool) (any, bool, error)) (any, bool, error) {
	var result any
	var kept bool
	_, err := w.UpdateText(path, func(current *string) (*string, error) {
		var value any
		if current != nil {
			parsed, err := ParseJSON([]byte(*current))
			if err != nil {
				return nil, err
			}
			value = parsed
		}
		var err error
		if result, kept, err = apply(value, current != nil); err != nil || !kept {
			return nil, err
		}
		text, err := DumpSharedJSON(result)
		return &text, err
	})
	if err != nil {
		return nil, false, err
	}
	return result, kept, nil
}

// SharedWrites writes a machine's shared files. Its roots are explicit: an
// empty Workspace means none is selected, while the identity's files stay
// shared regardless.
type SharedWrites struct {
	Identity  string
	Workspace string
	Timeout   time.Duration
}

// NewSharedWrites writes under the identity root and the workspace root
// ("" for none), waiting SharedWriteTimeout for another writer.
func NewSharedWrites(identity, workspace string) *SharedWrites {
	return &SharedWrites{Identity: identity, Workspace: workspace, Timeout: SharedWriteTimeout}
}

// Transaction runs apply under the identity's lock and the workspace's.
func (s *SharedWrites) Transaction(apply func(*Writer) error) error {
	identity, err := AcquireIdentityLock(s.Identity, s.Timeout)
	if err != nil {
		return err
	}
	defer identity.Release()
	if s.Workspace == "" {
		return apply(identity.Writer())
	}
	workspace, err := identity.Workspace(s.Workspace, s.Timeout)
	if err != nil {
		return err
	}
	defer workspace.Release()
	return apply(workspace.Writer())
}

// At runs apply under the locks path needs. A device-local path takes none,
// but apply still gets a Writer, so its read and write cannot straddle a lock.
func (s *SharedWrites) At(path string, apply func(*Writer) error) error {
	area, names, found, err := areaOf(path, areasOf(s.Identity, s.Workspace)...)
	switch {
	case err != nil:
		return err
	case !found || !sharedNames(names):
		return apply(&Writer{roots: []string{s.Identity, s.Workspace}, unlocked: true})
	case area != WorkspaceArea(s.Identity):
		return s.Transaction(apply)
	}
	identity, err := AcquireIdentityLock(s.Identity, s.Timeout)
	if err != nil {
		return err
	}
	defer identity.Release()
	return apply(identity.Writer())
}
