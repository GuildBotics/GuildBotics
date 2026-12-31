//go:build !unix

package branvil

import (
	"context"
	"os"
	"syscall"
	"time"

	"guildbotics/go/internal/base"
)

// groupAttr leaves Git in this process's group.
func groupAttr() *syscall.SysProcAttr { return nil }

// stopGroup kills p.
func stopGroup(p *os.Process) error { return p.Kill() }

func killGroup(p *os.Process) error { return p.Kill() }

func (l Layout) gitLock(ctx context.Context) (*os.File, error) {
	for {
		lock, err := base.TryLock(l.path("git", "service.lock"))
		if err != nil {
			return nil, err
		}
		if lock != nil {
			return lock.File(), nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}
