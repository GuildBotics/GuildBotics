//go:build unix

package branvil

import (
	"os"
	"syscall"
)

// groupAttr starts Git as the leader of its own process group.
func groupAttr() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setpgid: true} }

// stopGroup sends SIGTERM to the group of p: Git and the hooks it started.
func stopGroup(p *os.Process) error { return syscall.Kill(-p.Pid, syscall.SIGTERM) }
