package base

import (
	"io/fs"
	"path/filepath"
)

// Canonicalize is the path with every link resolved, as Rust's
// fs::canonicalize (realpath) spells it on Linux.
func Canonicalize(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", &fs.PathError{Op: "realpath", Path: path, Err: errRelative}
	}
	return filepath.EvalSymlinks(path)
}
