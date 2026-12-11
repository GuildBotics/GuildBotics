package environment

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

// allowUnprivilegedCreate is SYMBOLIC_LINK_FLAG_ALLOW_UNPRIVILEGED_CREATE.
const allowUnprivilegedCreate = 0x2

// symlink makes to a link to target, a directory's when directory: Windows
// makes the two kinds apart, and the target of a link being copied may not
// be there yet for the OS to look at.
func symlink(target, to string, directory bool) error {
	targetName, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	linkName, err := windows.UTF16PtrFromString(to)
	if err != nil {
		return err
	}
	var flags uint32
	if directory {
		flags = windows.SYMBOLIC_LINK_FLAG_DIRECTORY
	}
	// Developer mode lets an unprivileged process make links; an older
	// Windows refuses the flag.
	err = windows.CreateSymbolicLink(linkName, targetName, flags|allowUnprivilegedCreate)
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		err = windows.CreateSymbolicLink(linkName, targetName, flags)
	}
	if err != nil {
		return &os.LinkError{Op: "symlink", Old: target, New: to, Err: err}
	}
	return nil
}
