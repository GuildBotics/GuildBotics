package workspace

import (
	"os"
	"syscall"
)

// nonblock: Windows opens a pipe only by its own namespace.
const nonblock = 0

// groupAttr starts a child in a new process group.
func groupAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}

// killGroup kills p.
func killGroup(p *os.Process) error { return p.Kill() }
