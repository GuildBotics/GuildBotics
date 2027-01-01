package base

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

const (
	dropPrivilegesRole = "drop-privileges"
	nextRole           = "GB_TEST_NEXT_ROLE"
)

func init() {
	// Root in a user namespace may map only UID 0, so the bounding set
	// loses the capabilities that bypass permissions, and the binary
	// re-executes as the role it was asked for.
	testRoles[dropPrivilegesRole] = func() int {
		runtime.LockOSThread()
		for _, capability := range []uintptr{unix.CAP_DAC_OVERRIDE, unix.CAP_DAC_READ_SEARCH} {
			present, err := unix.PrctlRetInt(unix.PR_CAPBSET_READ, capability, 0, 0, 0)
			if err != nil {
				fmt.Fprintln(os.Stderr, "reading the capability bounding set:", err)
				return 1
			}
			// Even a redundant drop requires CAP_SETPCAP.
			if present == 0 {
				continue
			}
			if err := unix.Prctl(unix.PR_CAPBSET_DROP, capability, 0, 0, 0); err != nil {
				fmt.Fprintln(os.Stderr, "dropping a capability:", err)
				return 1
			}
		}
		binary, err := os.Executable()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		env := slices.DeleteFunc(os.Environ(), func(v string) bool { return strings.HasPrefix(v, "GB_TEST_ROLE=") })
		err = syscall.Exec(binary, os.Args, append(env, "GB_TEST_ROLE="+os.Getenv(nextRole)))
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
}

// unprivileged needs nothing more: the role drops the privileges itself.
func unprivileged(*exec.Cmd) {}
