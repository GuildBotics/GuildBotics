package vm

import "golang.org/x/sys/unix"

// cloneFile copies src to dst, a new file, sharing its blocks.
func cloneFile(src, dst string) error { return unix.Clonefile(src, dst, unix.CLONE_NOFOLLOW) }
