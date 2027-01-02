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

// ViewOf reads the config directory dir, or the templates laid out as one.
func ViewOf(dir string) View { return View{dir} }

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

// Path is name in the config directory, checking its spelling. The file
// there is opened through the view, or through a Writer.
func (v View) Path(name string) (string, error) {
	if strings.TrimSpace(name) == "" ||
		filepath.IsAbs(name) ||
		strings.HasPrefix(name, "/") || strings.HasPrefix(name, `\`) ||
		len(name) > 1 && name[1] == ':' ||
		slices.Contains(strings.FieldsFunc(name, isPathSeparator), "..") {
		return "", errors.New("invalid config path: " + name)
	}
	return filepath.Join(v.config, name), nil
}

// area is the managed directory holding the config directory.
func (v View) area() base.Area { return base.Area(filepath.Dir(v.config)) }

// Stat is what name is; nil when there is nothing.
func (v View) Stat(name string) (fs.FileInfo, error) {
	path, err := v.Path(name)
	if err != nil {
		return nil, err
	}
	info, err := v.area().Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return info, err
}

// ReadDir lists the directory name; nothing when there is none.
func (v View) ReadDir(name string) ([]fs.DirEntry, error) {
	path, err := v.Path(name)
	if err != nil {
		return nil, err
	}
	entries, err := v.area().ReadDir(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return entries, err
}

type invalidUTF8 struct{}

func (invalidUTF8) Error() string { return base.T("", "runtime.decode.invalid_utf8") }
func (invalidUTF8) DecodeReason(language string) string {
	return base.T(language, "runtime.decode.invalid_utf8")
}

// ReadConfig is the config file name; nil when there is none.
func (v View) ReadConfig(name string) (*Snapshot, error) {
	path, err := v.Path(name)
	if err != nil {
		return nil, err
	}
	data, present, err := v.area().ReadIfPresent(path)
	if err != nil || !present {
		return nil, err
	}
	if !utf8.Valid(data) {
		return nil, WrapFile(path, invalidUTF8{})
	}
	return &Snapshot{"config/" + name, path, BlobID(data), string(data)}, nil
}

// StrictMapping accepts an absent or blank file, but never treats a
// non-mapping document as an empty configuration.
func (s *Snapshot) StrictMapping() (map[string]any, error) {
	if s == nil || strings.TrimSpace(s.Content) == "" {
		return map[string]any{}, nil
	}
	value, err := ParseYAML(s.Content)
	if err != nil {
		return nil, WrapFile(s.Path, err)
	}
	mapping, ok := value.(map[string]any)
	if !ok {
		return nil, WrapFile(s.Path, &YAMLError{shape: true})
	}
	return mapping, nil
}

// CheckedMapping returns the revision and mapping from a single read.
func (v View) CheckedMapping(name string) (*Snapshot, map[string]any, error) {
	snapshot, err := v.ReadConfig(name)
	if err != nil {
		return nil, nil, WrapFile(filepath.Join(v.config, name), err)
	}
	mapping, err := snapshot.StrictMapping()
	return snapshot, mapping, err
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

// Places are dir and the directories under it. A link among them is an error.
func (v View) Places(dir string) ([]string, error) {
	path, err := v.Path(dir)
	if err != nil {
		return nil, err
	}
	places := []string{path}
	entries, err := v.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if entry.Type().IsRegular() {
			continue
		}
		name := dir + "/" + entry.Name()
		info, err := v.Stat(name)
		if base.IsManagedLink(err) {
			return nil, err
		}
		if info == nil || !info.IsDir() {
			continue
		}
		inner, err := v.Places(name)
		if err != nil {
			return nil, err
		}
		places = append(places, inner...)
	}
	return places, nil
}

// Files are the files under dir, sorted by component. A link is an error: what
// it leads to is neither compared nor written.
func (v View) Files(dir string) ([]string, error) {
	var paths []string
	var walk func(string) error
	walk = func(name string) error {
		entries, err := v.ReadDir(name)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			child := strings.Join(slices.DeleteFunc(
				strings.FieldsFunc(name+"/"+entry.Name(), isPathSeparator),
				func(part string) bool { return part == "." },
			), "/")
			if !utf8.ValidString(child) {
				return errors.New("non UTF-8 config path")
			}
			switch {
			case entry.IsDir():
				err = walk(child)
			case entry.Type().IsRegular():
				paths = append(paths, child)
			default:
				// A link is refused; a pipe or a socket is no config file.
				if _, err = v.Stat(child); !base.IsManagedLink(err) {
					err = nil
				}
			}
			if err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(dir); err != nil {
		return nil, err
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
			members, err := v.Files(dir)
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
	paths, err := v.Files(dir)
	if err != nil {
		return nil, err
	}
	return v.Revisions(append(paths, dir+"/")...)
}
