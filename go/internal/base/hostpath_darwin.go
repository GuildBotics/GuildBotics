package base

/*
#include <stdlib.h>
*/
import "C"

import (
	"io/fs"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

// Canonicalize is the path with every link resolved, as Rust's
// fs::canonicalize spells it: libc realpath, which also spells each name
// in the case it has on disk.
func Canonicalize(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", &fs.PathError{Op: "realpath", Path: path, Err: errRelative}
	}
	if strings.IndexByte(path, 0) >= 0 {
		return "", &fs.PathError{Op: "realpath", Path: path, Err: syscall.EINVAL}
	}
	name := C.CString(path)
	defer C.free(unsafe.Pointer(name))
	real, err := C.realpath(name, nil)
	if real == nil {
		return "", &fs.PathError{Op: "realpath", Path: path, Err: err}
	}
	defer C.free(unsafe.Pointer(real))
	return C.GoString(real), nil
}
