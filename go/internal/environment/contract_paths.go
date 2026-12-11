package environment

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// Host paths are compared by their components, as Rust's Path compares
// them: "." and repeated separators name nothing, ".." stays a name.

// pathParts are the root of path (its volume and separator, "" when it is
// relative) and its names.
func pathParts(path string) (string, []string) {
	volume := filepath.VolumeName(path)
	if len(volume) == 2 && volume[1] == ':' {
		volume = strings.ToUpper(volume)
	}
	rest := path[len(filepath.VolumeName(path)):]
	root := volume
	if rest != "" && os.IsPathSeparator(rest[0]) {
		root += string(filepath.Separator)
	}
	var names []string
	for _, name := range strings.FieldsFunc(rest, func(r rune) bool { return r < utf8.RuneSelf && os.IsPathSeparator(uint8(r)) }) {
		if name != "." {
			names = append(names, name)
		}
	}
	return root, names
}

// spell is the path of root and names.
func spell(root string, names []string) string {
	return root + strings.Join(names, string(filepath.Separator))
}

// within is whether path is root or below it.
func within(path, root string) bool {
	_, ok := below(path, root)
	return ok
}

// below are the names of path under root; false when path is not root or
// below it.
func below(path, root string) ([]string, bool) {
	pathRoot, names := pathParts(path)
	rootRoot, rootNames := pathParts(root)
	if pathRoot != rootRoot || len(names) < len(rootNames) || !slices.Equal(names[:len(rootNames)], rootNames) {
		return nil, false
	}
	return names[len(rootNames):], true
}

// depth is how many components path has.
func depth(path string) int {
	_, names := pathParts(path)
	return len(names)
}

// foldedParts are the components of path compared as Windows and macOS
// compare names: each decomposed (NFD), then fully case folded, apart, so
// sibling prefixes stay distinct.
func foldedParts(path string) []string {
	root, names := pathParts(path)
	parts := make([]string, 0, len(names)+1)
	for _, name := range append([]string{root}, names...) {
		parts = append(parts, cases.Fold().String(norm.NFD.String(name)))
	}
	return parts
}

// foldedWithin is within, comparing names as Windows and macOS do.
func foldedWithin(path, root string) bool {
	names, rootNames := foldedParts(path), foldedParts(root)
	return len(names) >= len(rootNames) && slices.Equal(names[:len(rootNames)], rootNames)
}

// maxLinks is how many links protectedNames follows, as the OS does.
const maxLinks = 40

// protectedNames are the names that reach path: path itself, and each link
// on the way followed to its destination, absent tails kept. What cannot be
// traversed closes the name of the obstacle, so unrelated work goes on.
func protectedNames(path string) []string {
	root, names := pathParts(path)
	current := spell(root, names)
	seen := []string{current}
	add := func(name string) {
		if !slices.Contains(seen, name) {
			seen = append(seen, name)
		}
	}
	for range maxLinks {
		root, names := pathParts(current)
		var prefix []string
		followed := false
		for i, name := range names {
			if name == ".." {
				prefix = prefix[:max(len(prefix)-1, 0)]
			} else {
				prefix = append(prefix, name)
			}
			at := spell(root, prefix)
			info, err := os.Lstat(at)
			switch {
			case err == nil && info.Mode()&fs.ModeSymlink != 0:
				destination, err := os.Readlink(at)
				if err != nil {
					return seen
				}
				// A link before ".." is followed before the parent is
				// read, so the tail stays as it is.
				if !filepath.IsAbs(destination) {
					destination = spell(root, prefix[:len(prefix)-1]) + string(filepath.Separator) + destination
				}
				nextRoot, nextNames := pathParts(destination)
				next := spell(nextRoot, append(nextNames, names[i+1:]...))
				if slices.Contains(seen, next) {
					return seen
				}
				current = next
				seen = append(seen, next)
				followed = true
			case err == nil && !info.IsDir() && i+1 < len(names):
				// A file cannot be traversed to read a later "..".
				add(at)
				return seen
			case err == nil:
				continue
			case errors.Is(err, fs.ErrNotExist):
				if slices.Contains(names[i+1:], "..") {
					add(at)
				}
				return seen
			default:
				return seen
			}
			break
		}
		if !followed {
			add(spell(root, prefix))
			return seen
		}
	}
	return seen
}
