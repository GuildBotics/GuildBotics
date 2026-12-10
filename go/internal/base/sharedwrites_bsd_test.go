//go:build unix && !linux

package base

import (
	"os"
	"os/exec"
	"syscall"
)

const (
	dropPrivilegesRole = "drop-privileges"
	nextRole           = "GB_TEST_NEXT_ROLE"
)

func init() {
	// The process already runs as nobody: play the role asked for.
	testRoles[dropPrivilegesRole] = func() int { return testRoles[os.Getenv(nextRole)]() }
}

// unprivileged runs cmd as nobody, from a directory nobody can enter.
func unprivileged(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 65534, Gid: 65534}}
	cmd.Dir = "/"
}
