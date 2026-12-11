//go:build unix

package workspace

import (
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// nonblock keeps opening a FIFO from waiting for its writer.
const nonblock = unix.O_NONBLOCK

// groupAttr starts a child as the leader of its own process group.
func groupAttr() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setpgid: true} }

// killGroup kills the group of p: the child and what it started.
func killGroup(p *os.Process) error { return syscall.Kill(-p.Pid, syscall.SIGKILL) }
