//go:build !unix

package branvil

import (
	"context"
	"errors"
	"os"
	"syscall"
)

// groupAttr leaves Git in this process's group.
func groupAttr() *syscall.SysProcAttr { return nil }

// stopGroup kills p.
func stopGroup(p *os.Process) error { return p.Kill() }

func killGroup(p *os.Process) error { return p.Kill() }

func (Layout) gitLock(context.Context) (*os.File, error) {
	return nil, errors.New("Branvil requires Unix file locking")
}
