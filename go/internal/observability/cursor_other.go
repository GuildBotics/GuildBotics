//go:build !unix

package observability

import "io/fs"

// fileID is 0, 0: the cursor names the file by its anchor alone where the
// file system has no inode to give.
func fileID(fs.FileInfo) (device, inode uint64) { return 0, 0 }
