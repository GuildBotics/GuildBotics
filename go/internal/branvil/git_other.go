//go:build !unix

package branvil

import (
	"os"
	"syscall"
)

// groupAttr leaves Git in this process's group.
func groupAttr() *syscall.SysProcAttr { return nil }

// stopGroup kills p.
func stopGroup(p *os.Process) error { return p.Kill() }
