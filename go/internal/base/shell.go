package base

import "strings"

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
