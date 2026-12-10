//go:build !darwin && !linux

package vm

import "errors"

// cloneFile copies src to dst, a new file, sharing its blocks.
func cloneFile(src, dst string) error { return errors.ErrUnsupported }
