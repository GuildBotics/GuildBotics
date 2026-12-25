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

// sharedWriteLock is a root's lock, beside its device-local files.
func sharedWriteLock(root string) string {
	return filepath.Join(root, ".guildbotics", "local", "run", "shared-write.lock")
}

func holdSharedWrite(root string, timeout time.Duration) (*FileLock, error) {
	path := sharedWriteLock(root)
	started := time.Now()
	for {
		lock, err := TryLock(path)
		if err != nil || lock != nil {
			return lock, err
		}
		if time.Since(started) >= timeout {
			return nil, &SharedWriteBusyError{path}
		}
		time.Sleep(lockPoll)
	}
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

// LookupDirectories are the directories a name is looked up in to reach
// path, links resolved: where path's own links are, and those of each link
// on the way. Reaching path depends on the entries there.
func LookupDirectories(path string) ([]string, error) {
	var directories []string
	resolved, names, links := rootOf(path), components(path), 0
	for len(names) > 0 {
		name := names[0]
		names = names[1:]
		if name == "." {
			continue
		}
		directories = append(directories, resolved)
		if name == ".." {
			resolved = parentOf(resolved)
			continue
		}
		next := joinName(resolved, name)
		info, err := os.Lstat(next)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		if err != nil || info.Mode()&fs.ModeSymlink == 0 {
			resolved = next
			continue
		}
		if links++; links > 40 {
			return nil, &fs.PathError{Op: "resolve", Path: path, Err: errTooManyLinks}
		}
		target, err := os.Readlink(next)
		if err != nil {
			return nil, err
		}
		if filepath.IsAbs(target) {
			resolved = rootOf(target)
		}
		names = append(components(target), names...)
	}
	return directories, nil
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

// SharedRelativePath is path's name under root's .guildbotics when it is a
// shared file there (under config or state); false for a device-local file,
// a file elsewhere, and an empty root (no workspace selected).
func SharedRelativePath(path, root string) (string, bool, error) {
	if root == "" {
		return "", false, nil
	}
	base, err := ResolvedPath(filepath.Join(root, ".guildbotics"))
	if err != nil {
		return "", false, err
	}
	resolved, err := ResolvedPath(path)
	if err != nil || !within(resolved, base) {
		return "", false, err
	}
	relative := strings.TrimLeftFunc(resolved[len(base):], isSeparator)
	if !within(relative, "config") && !within(relative, "state") {
		return "", false, nil
	}
	return relative, true, nil
}

// IdentityLock holds the identity root's lock; only it acquires a
// workspace's.
type IdentityLock struct {
	root string
	lock *FileLock
}

// AcquireIdentityLock waits up to timeout for the identity root's lock.
func AcquireIdentityLock(root string, timeout time.Duration) (*IdentityLock, error) {
	resolved, err := ResolvedPath(root)
	if err != nil {
		return nil, err
	}
	lock, err := holdSharedWrite(resolved, timeout)
	if err != nil {
		return nil, err
	}
	return &IdentityLock{root: resolved, lock: lock}, nil
}

// Release drops the identity root's lock, after any workspace's.
func (l *IdentityLock) Release() { l.lock.Release() }

// Writer writes under the identity root's lock only.
func (l *IdentityLock) Writer() *Writer { return &Writer{roots: []string{l.root}} }

// Workspace waits up to timeout for the workspace root's lock too. A
// workspace whose root is the identity's reuses the held lock.
func (l *IdentityLock) Workspace(root string, timeout time.Duration) (*WorkspaceLock, error) {
	resolved, err := ResolvedPath(root)
	if err != nil {
		return nil, err
	}
	workspace := &WorkspaceLock{identity: l, root: resolved}
	if resolved != l.root {
		if workspace.lock, err = holdSharedWrite(resolved, timeout); err != nil {
			return nil, err
		}
	}
	return workspace, nil
}

// WorkspaceLock holds a workspace root's lock beside its identity's.
type WorkspaceLock struct {
	identity *IdentityLock
	root     string
	lock     *FileLock
}

// Release drops the workspace root's lock; the identity's stays held.
func (l *WorkspaceLock) Release() {
	if l.lock != nil {
		l.lock.Release()
	}
}

// Writer writes under both locks.
func (l *WorkspaceLock) Writer() *Writer {
	return &Writer{roots: []string{l.identity.root, l.root}}
}

// Writer is a write capability, lent for the time a lock is held. Helpers
// within a larger operation reuse it.
type Writer struct {
	roots    []string
	unlocked *SharedWrites // set for a writer of non-shared files
}

// Check refuses a path the writer may not replace or remove: a shared one
// when it holds no lock, and one outside the roots it holds otherwise. Both
// change the name itself, so its directory has to pass as well as where its
// link leads.
func (w *Writer) Check(path string) error {
	if err := w.checkTarget(path); err != nil {
		return err
	}
	return w.checkTarget(filepath.Dir(path))
}

// CheckInside is Writer.Check of a workspace's device-local file, which takes
// no lock: path may be changed only inside the .guildbotics of root.
func CheckInside(root, path string) error {
	return (&Writer{roots: []string{root}}).Check(path)
}

// checkTarget is Check of only where path leads, its last link followed. A
// path has to be spelled plainly: ".." after a link names one directory to
// the OS and another to filepath.Dir.
func (w *Writer) checkTarget(path string) error {
	if path != filepath.Clean(path) {
		return &PathProblem{Kind: PathInvalid, Path: path}
	}
	if w.unlocked != nil {
		for _, root := range []string{w.unlocked.Identity, w.unlocked.Workspace} {
			if _, shared, err := SharedRelativePath(path, root); err != nil {
				return err
			} else if shared {
				return errors.New("a shared path requires a held lock")
			}
		}
		return nil
	}
	resolved, err := ResolvedPath(path)
	if err != nil {
		return err
	}
	for _, root := range w.roots {
		base, err := ResolvedPath(filepath.Join(root, ".guildbotics"))
		if err != nil {
			return err
		}
		if within(resolved, base) {
			return nil
		}
	}
	return errors.New("write lies outside the held roots")
}

// WriteBytes replaces path with data.
func (w *Writer) WriteBytes(path string, data []byte) error {
	if err := w.Check(path); err != nil {
		return err
	}
	return AtomicWrite(path, data)
}

// WriteMode is WriteBytes, the file having the Unix mode.
func (w *Writer) WriteMode(path string, data []byte, mode fs.FileMode) error {
	if err := w.Check(path); err != nil {
		return err
	}
	return AtomicWriteMode(path, data, mode)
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

// Delete removes the file at path, if there is one.
func (w *Writer) Delete(path string) error {
	if err := w.Check(path); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// RemoveTree removes a dedicated directory without following the links in
// it. The directory has to exist.
func (w *Writer) RemoveTree(path string) error {
	if err := w.Check(path); err != nil {
		return err
	}
	if _, err := os.Lstat(path); err != nil {
		return err
	}
	return os.RemoveAll(path)
}

// AppendText appends text to path, creating it and its directories. It
// writes where a link at path leads.
func (w *Writer) AppendText(path, text string) error {
	if err := w.checkTarget(path); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o666)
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
	if err := w.Check(path); err != nil {
		return nil, err
	}
	data, present, err := ReadIfPresent(path)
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

// At runs apply under the locks path needs. A device-local or unselected
// path takes none, but apply still gets a Writer, so its read and write
// cannot straddle a lock.
func (s *SharedWrites) At(path string, apply func(*Writer) error) error {
	if _, shared, err := SharedRelativePath(path, s.Identity); err != nil {
		return err
	} else if shared {
		identity, err := AcquireIdentityLock(s.Identity, s.Timeout)
		if err != nil {
			return err
		}
		defer identity.Release()
		return apply(identity.Writer())
	}
	if _, shared, err := SharedRelativePath(path, s.Workspace); err != nil {
		return err
	} else if shared {
		return s.Transaction(apply)
	}
	return apply(&Writer{unlocked: s})
}
