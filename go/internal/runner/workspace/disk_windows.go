package workspace

import (
	"io/fs"
	"math"
	"unsafe"

	"golang.org/x/sys/windows"
)

var getCompressedFileSize = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetCompressedFileSizeW")

// Allocated is the bytes path takes on its disk: a sparse image's holes
// take none. (INVALID_FILE_SIZE, all ones, is a size only when the error is
// ERROR_SUCCESS.)
func Allocated(path string) (uint64, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, &fs.PathError{Op: "GetCompressedFileSizeW", Path: path, Err: err}
	}
	var high uint32
	low, _, callErr := getCompressedFileSize.Call(uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&high)))
	if uint32(low) == math.MaxUint32 && callErr != windows.ERROR_SUCCESS {
		return 0, &fs.PathError{Op: "GetCompressedFileSizeW", Path: path, Err: callErr}
	}
	return uint64(high)<<32 | uint64(uint32(low)), nil
}
