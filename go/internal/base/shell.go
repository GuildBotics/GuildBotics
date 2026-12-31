package base

import (
	"path/filepath"
	"runtime"
	"strings"
)

// GitPath is a Windows path as Git's shell takes it: forward slashes,
// without the \\?\ prefix, a UNC path as //server/share.
func GitPath(path string) string {
	if runtime.GOOS != "windows" {
		return path
	}
	path = strings.ReplaceAll(path, `\`, "/")
	path = strings.TrimPrefix(path, "//?/")
	if unc, ok := strings.CutPrefix(path, "UNC/"); ok {
		return "//" + unc
	}
	return path
}

// DisplayPath spells a canonical path for the user in native separators,
// without the Windows extended-length prefix.
func DisplayPath(path string) string {
	return filepath.FromSlash(GitPath(path))
}

// ManagedCLICommand is the managed executable and its arguments as every
// host instruction spells them, quoted for a POSIX shell.
func ManagedCLICommand(executable string, arguments ...string) string {
	return ShellJoin(append([]string{executable}, arguments...)...)
}

// ShellJoin is Python's shlex.join: a value other than letters, digits and
// "_@%+=:,./-" is single-quoted, with each ' written '"'"'.
func ShellJoin(values ...string) string {
	quoted := make([]string, len(values))
	for i, value := range values {
		if value != "" && strings.Trim(value, shellSafe) == "" {
			quoted[i] = value
		} else {
			quoted[i] = "'" + strings.ReplaceAll(value, "'", `'"'"'`) + "'"
		}
	}
	return strings.Join(quoted, " ")
}

const shellSafe = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_@%+=:,./-"
