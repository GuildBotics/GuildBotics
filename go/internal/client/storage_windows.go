//go:build amd64

package client

import (
	"fmt"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/runner/native"
)

func prepareWindowsStorage(root, language string) (string, error) {
	data, err := native.WindowsDataDir(root, language)
	if err != nil {
		return "", err
	}
	return native.WindowsHome(data), secureWindowsStorage(data, language)
}

func storageProblem(language, path string, err error) error {
	return fmt.Errorf("%s: %w", base.T(language, "cli.server.runner_windows_storage", "path", path), err)
}

// Validate from the volume down before creating anything. Never adopt a
// missing data root on a volume where other users can create directories.
func secureWindowsStorage(data, language string) error {
	data = filepath.Clean(data)
	volume := filepath.VolumeName(data)
	if len(volume) != 2 || volume[1] != ':' || filepath.Dir(data) == data {
		return storageProblem(language, data, windows.ERROR_INVALID_NAME)
	}
	var ancestors []string
	for dir := filepath.Dir(data); ; dir = filepath.Dir(dir) {
		ancestors = append(ancestors, dir)
		if filepath.Dir(dir) == dir {
			break
		}
	}
	for i := len(ancestors) - 1; i >= 0; i-- {
		dir := ancestors[i]
		mask := parentMask
		if filepath.Dir(dir) == dir {
			mask = volumeMask
		}
		if err := checkDirectory(dir, mask); err != nil {
			return storageProblem(language, dir, err)
		}
	}
	if err := checkAdminDirectory(data); err != nil {
		return storageProblem(language, data, err)
	}
	for _, path := range []string{filepath.Join(data, "work"), filepath.Join(data, "msb-home"), filepath.Join(data, "member-runs"), filepath.Join(data, "runtime"), native.WindowsHome(data)} {
		if err := os.Mkdir(path, 0700); err != nil && !os.IsExist(err) {
			return storageProblem(language, path, err)
		}
		if err := checkAdminDirectory(path); err != nil {
			return storageProblem(language, path, err)
		}
	}
	return nil
}

var (
	directoryAttributes = windows.GetFileAttributes
	directorySecurity   = func(path string) (*windows.SECURITY_DESCRIPTOR, error) {
		return windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	}
)

// A volume root cannot be renamed or removed. Modify on the volume
// itself does not grant deletion of its protected children. A zero mask
// selects the stricter administrator-only policy for managed directories.
const (
	fileDeleteChild                     = 0x40 // FILE_DELETE_CHILD
	volumeMask      windows.ACCESS_MASK = windows.WRITE_DAC | windows.WRITE_OWNER | fileDeleteChild | windows.GENERIC_WRITE | windows.GENERIC_ALL
	parentMask                          = volumeMask | windows.DELETE | windows.FILE_WRITE_ATTRIBUTES
)

func checkAdminDirectory(path string) error { return checkDirectory(path, 0) }

func checkDirectory(path string, mask windows.ACCESS_MASK) error {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	attrs, err := directoryAttributes(name)
	if err != nil {
		return err
	}
	if attrs&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_REPARSE_POINT) != windows.FILE_ATTRIBUTE_DIRECTORY {
		return windows.ERROR_ACCESS_DENIED
	}
	sd, err := directorySecurity(path)
	if err != nil {
		return err
	}
	if !safeACL(sd, mask) {
		return &os.PathError{Op: "ACL", Path: path, Err: windows.ERROR_ACCESS_DENIED}
	}
	return nil
}

// A user who owns the directory could restore write access even without
// an explicit grant in its current DACL.
func safeACL(sd *windows.SECURITY_DESCRIPTOR, mask windows.ACCESS_MASK) bool {
	ancestor := mask != 0
	trusted := func(sid *windows.SID) bool {
		return sid != nil && (sid.IsWellKnown(windows.WinBuiltinAdministratorsSid) || sid.IsWellKnown(windows.WinLocalSystemSid) ||
			// Windows Modules Installer owns Program Files.
			ancestor && sid.String() == "S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464")
	}
	owner, _, err := sd.Owner()
	if err != nil || !trusted(owner) {
		return false
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil {
		return false
	}

	const propagate = windows.OBJECT_INHERIT_ACE | windows.CONTAINER_INHERIT_ACE
	inherited := false
	for i := uint32(0); i < uint32(acl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if windows.GetAce(acl, i, &ace) != nil || ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return false
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		// An ancestor may allow reads and sibling creation, but no
		// replacement of this component or deletion of its children.
		if ancestor && (ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 ||
			ace.Mask&mask == 0) {
			continue
		}
		if !trusted(sid) {
			return false
		}
		if sid.IsWellKnown(windows.WinBuiltinAdministratorsSid) && ace.Header.AceFlags&propagate == propagate {
			inherited = true
		}
	}
	return ancestor || inherited
}
