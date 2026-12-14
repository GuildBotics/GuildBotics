//go:build linux || (darwin && !cgo)

package base

import (
	"io/fs"
	"path/filepath"
)

// Canonicalize is the path with every link resolved, using Go's path resolver.
func Canonicalize(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", &fs.PathError{Op: "realpath", Path: path, Err: errRelative}
	}
	return filepath.EvalSymlinks(path)
}
