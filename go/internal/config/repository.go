package config

import (
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"unicode/utf8"

	"guildbotics/go/internal/base"
)

// Revisions maps a config path ("dir/" for a directory's membership) to its
// revision; an empty revision says the path does not exist.
type Revisions map[string]string

// BlobID is Git's blob ID of data: the revision of a config file.
func BlobID(data []byte) string {
	hash := sha1.New()
	hash.Write([]byte("blob " + strconv.Itoa(len(data)) + "\x00"))
	hash.Write(data)
	return hex.EncodeToString(hash.Sum(nil))
}

// StaleConfigWriteError refuses a write whose revisions are not current,
// with the current revisions of the root it was refused in.
type StaleConfigWriteError struct {
	RelativePath string
	Revisions    Revisions
}

func (e *StaleConfigWriteError) Error() string {
	return e.RelativePath + " changed since it was read"
}

// InvalidRevisionPathError is a revision naming a path outside the config
// directory: the request is wrong, not the screen it came from.
type InvalidRevisionPathError struct{ Reason string }

func (e *InvalidRevisionPathError) Error() string { return e.Reason }

// Snapshot is a config file as it was read.
type Snapshot struct {
	RelativePath string // config/<name>
	Path         string
	BlobID       string
	Content      string
}

// Value is the snapshot's YAML as JSON values.
func (s *Snapshot) Value() (any, error) {
	value, err := ParseYAML(s.Content)
	if err != nil {
		return nil, base.RecordDecodeError("", s.RelativePath, err)
	}
	return value, nil
}

// errNoWorkspace refuses a workspace's config or secrets when none is selected.
var errNoWorkspace = errors.New("no workspace selected")

// Repository compares, applies and observes config revisions in one
// shared-write span over the identity root and the selected workspace.
type Repository struct {
	writes *base.SharedWrites
	view   View
}

// View reads one root's config. Reads within an existing transaction take
// no other lock.
type View struct{ config string }

// NewRepository is the repository of writes' workspace, which must be set.
func NewRepository(writes *base.SharedWrites) (*Repository, error) {
	if writes.Workspace == "" {
		return nil, errNoWorkspace
	}
	return &Repository{writes, View{filepath.Join(writes.Workspace, ".guildbotics", "config")}}, nil
}

// IdentityRoot is the machine's identity root, whose config holds the
// members' identities.
func (r *Repository) IdentityRoot() string { return r.writes.Identity }

// IdentityView reads the identity root's config, which shares the
// repository's outer lock.
func (r *Repository) IdentityView() View {
	return View{filepath.Join(r.writes.Identity, ".guildbotics", "config")}
}

// View is the workspace's config, read without a lock: a reader reporting
// revisions takes them from the very bytes it read, so a later save of
// what it read is compared against what it saw.
func (r *Repository) View() View { return r.view }

// ReadConfig is the workspace's config file name; nil when there is none.
func (r *Repository) ReadConfig(name string) (*Snapshot, error) { return r.view.ReadConfig(name) }

// Revisions are the paths' revisions, read under the locks.
func (r *Repository) Revisions(paths ...string) (Revisions, error) {
	var revisions Revisions
	err := r.writes.Transaction(func(*base.Writer) (err error) {
		revisions, err = r.view.Revisions(paths...)
		return err
	})
	return revisions, err
}

// TreeRevisions are dir's revisions and its files', read under the locks.
func (r *Repository) TreeRevisions(dir string) (Revisions, error) {
	var revisions Revisions
	err := r.writes.Transaction(func(*base.Writer) (err error) {
		revisions, err = r.view.TreeRevisions(dir)
		return err
	})
	return revisions, err
}

// Write compares, in one transaction with both roots locked, the revisions
// expected names: those of identityPaths in the identity root, every other
// one in the workspace's, the identity root first. A path left out is not
// compared. Then it runs apply and answers what report observes, both
// still under the locks.
func (r *Repository) Write(
	expected Revisions,
	identityPaths []string,
	apply func(View, *base.Writer) error,
	report func(View) (Revisions, error),
) (Revisions, error) {
	identity := r.IdentityView()
	inIdentity := func(path string) bool { return slices.Contains(identityPaths, path) }
	root := func(path string) View {
		if inIdentity(path) {
			return identity
		}
		return r.view
	}
	paths := slices.Sorted(maps.Keys(expected))
	for _, path := range paths {
		if _, err := root(path).Path(strings.TrimSuffix(path, "/")); err != nil {
			return nil, &InvalidRevisionPathError{path + ": " + err.Error()}
		}
	}
	var revisions Revisions
	err := r.writes.Transaction(func(w *base.Writer) error {
		for _, identityRoot := range []bool{true, false} {
			current := Revisions{}
			for _, path := range paths {
				if inIdentity(path) != identityRoot {
					continue
				}
				now, err := root(path).Revisions(path)
				if err != nil {
					return err
				}
				maps.Copy(current, now)
			}
			for _, path := range slices.Sorted(maps.Keys(current)) {
				if expected[path] != current[path] {
					return &StaleConfigWriteError{"config/" + strings.TrimRight(path, "/"), current}
				}
			}
		}
		if err := apply(r.view, w); err != nil {
			return err
		}
		var err error
		revisions, err = report(r.view)
		return err
	})
	if err != nil {
		return nil, err
	}
	return revisions, nil
}

func isPathSeparator(c rune) bool { return c < 0x80 && os.IsPathSeparator(uint8(c)) }

// Path is name in the config directory, checking both its spelling and
// where its links lead.
func (v View) Path(name string) (string, error) {
	if strings.TrimSpace(name) == "" ||
		filepath.IsAbs(name) ||
		strings.HasPrefix(name, "/") || strings.HasPrefix(name, `\`) ||
		len(name) > 1 && name[1] == ':' ||
		slices.Contains(strings.FieldsFunc(name, isPathSeparator), "..") {
		return "", errors.New("invalid config path: " + name)
	}
	joined := filepath.Join(v.config, name)
	resolved, err := base.ResolvedPath(joined)
	if err != nil {
		return "", err
	}
	config, err := base.ResolvedPath(v.config)
	if err != nil {
		return "", err
	}
	if resolved != config && !strings.HasPrefix(resolved, strings.TrimSuffix(config, string(filepath.Separator))+string(filepath.Separator)) {
		return "", errors.New("config path escapes config/: " + name)
	}
	return joined, nil
}

// CheckAbsent is nil when there is nothing at path, which did not open, and
// an error when a link on the way to it leads nowhere.
func CheckAbsent(path string) error {
	for {
		_, err := os.Lstat(path)
		if err == nil {
			if _, err = os.Stat(path); errors.Is(err, fs.ErrNotExist) {
				// Not fs.ErrNotExist, which callers take for no file.
				return &fs.PathError{Op: "open", Path: path, Err: errors.New("the link leads nowhere")}
			}
			return err
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		parent := filepath.Dir(path)
		if parent == path {
			return nil
		}
		path = parent
	}
}

// stat is what name is, through links checked as Path checks them; nil when
// there is nothing.
func (v View) stat(name string) (fs.FileInfo, error) {
	path, err := v.Path(name)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, CheckAbsent(path)
	}
	return info, err
}

// ReadConfig is the config file name; nil when there is none, or only a link
// that leads nowhere, which saving replaces.
func (v View) ReadConfig(name string) (*Snapshot, error) {
	path, err := v.Path(name)
	if err != nil {
		return nil, err
	}
	data, present, err := base.ReadIfPresent(path)
	if err != nil || !present {
		return nil, err
	}
	if !utf8.Valid(data) {
		return nil, &fs.PathError{Op: "read", Path: path, Err: errors.New("invalid utf-8 sequence")}
	}
	return &Snapshot{"config/" + name, path, BlobID(data), string(data)}, nil
}

// ReadMapping is the YAML mapping in the file name of the configuration
// directory dir, checked as View.Path checks it; nil when there is no file or
// it holds something else.
func ReadMapping(dir, name string) (map[string]any, error) {
	snapshot, err := View{dir}.ReadConfig(name)
	if err != nil || snapshot == nil {
		return nil, err
	}
	value, err := ParseYAML(snapshot.Content)
	mapping, _ := value.(map[string]any)
	return mapping, err
}

// walk visits the entries under the directory name, with what each leads to
// (nil for nothing), and enters those visit answers true for.
func (v View) walk(name string, visit func(child string, entry fs.DirEntry, info fs.FileInfo) bool) error {
	path, err := v.Path(name)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(path)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		parts := slices.DeleteFunc(
			strings.FieldsFunc(name+"/"+entry.Name(), isPathSeparator),
			func(part string) bool { return part == "." },
		)
		child := strings.Join(parts, "/")
		info, err := os.Stat(filepath.Join(path, entry.Name()))
		if err != nil {
			info = nil
		}
		if visit(child, entry, info) {
			if err := v.walk(child, visit); err != nil {
				return err
			}
		}
	}
	return nil
}

// Places are where dir and the directories under it really are, and with
// follow also what the links there lead to; each with whether it is a
// directory. A link the config is not read through leads nowhere. through
// are the directories that reaching them looks names up in.
func (v View) Places(dir string, follow bool) (places, through map[string]bool, err error) {
	places, through = map[string]bool{}, map[string]bool{}
	add := func(name string, isDir bool) bool {
		path, err := v.Path(name)
		if err != nil {
			return false
		}
		directories, err := base.LookupDirectories(path)
		if err != nil {
			return false
		}
		for _, directory := range directories {
			through[directory] = true
		}
		place, err := base.ResolvedPath(path)
		if _, seen := places[place]; err != nil || seen {
			return false
		}
		places[place] = isDir
		return isDir
	}
	if !add(dir, true) {
		return places, through, nil
	}
	return places, through, v.walk(dir, func(child string, entry fs.DirEntry, info fs.FileInfo) bool {
		isDir := info != nil && info.IsDir()
		linked := isDir || entry.Type()&fs.ModeSymlink != 0
		return (entry.IsDir() || follow && linked) && add(child, isDir)
	})
}

// treePaths are the files under dir, sorted by component. Directory links
// are not entered, as Python's rglob does not; file links are members,
// while reading them still checks where they lead.
func (v View) treePaths(dir string) ([]string, error) {
	var paths []string
	valid := true
	if err := v.walk(dir, func(child string, entry fs.DirEntry, info fs.FileInfo) bool {
		valid = valid && utf8.ValidString(child)
		if !entry.IsDir() && info != nil && info.Mode().IsRegular() {
			paths = append(paths, child)
		}
		return entry.IsDir()
	}); err != nil {
		return nil, err
	}
	if !valid {
		return nil, errors.New("non UTF-8 config path")
	}
	// pathlib compares components, not the slash-joined spelling.
	slices.SortFunc(paths, func(a, b string) int {
		return slices.Compare(strings.Split(a, "/"), strings.Split(b, "/"))
	})
	return paths, nil
}

// Revisions are the revisions of paths: a file's blob ID ("" when absent),
// and for "dir/" the blob ID of its files' "path\n" list.
func (v View) Revisions(paths ...string) (Revisions, error) {
	revisions := Revisions{}
	for _, name := range paths {
		if dir, ok := strings.CutSuffix(name, "/"); ok {
			members, err := v.treePaths(dir)
			if err != nil {
				return nil, err
			}
			var list strings.Builder
			for _, member := range members {
				list.WriteString(member + "\n")
			}
			revisions[name] = BlobID([]byte(list.String()))
			continue
		}
		snapshot, err := v.ReadConfig(name)
		if err != nil {
			return nil, err
		}
		revisions[name] = ""
		if snapshot != nil {
			revisions[name] = snapshot.BlobID
		}
	}
	return revisions, nil
}

// TreeRevisions are the revisions of dir's files and of "dir/".
func (v View) TreeRevisions(dir string) (Revisions, error) {
	paths, err := v.treePaths(dir)
	if err != nil {
		return nil, err
	}
	return v.Revisions(append(paths, dir+"/")...)
}
