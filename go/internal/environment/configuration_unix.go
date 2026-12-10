//go:build !windows

package environment

import "os"

// symlink makes to a link to target.
func symlink(target, to string, _ bool) error { return os.Symlink(target, to) }
