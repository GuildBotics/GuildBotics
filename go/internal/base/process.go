package base

import (
	"context"
	"os/exec"
	"path/filepath"
)

// Cmd is the child process configured by Command.
type Cmd = exec.Cmd

// Command is how code below the entry points starts a child process:
// program is an absolute path the entry resolved, and env and dir are built
// for the child, never this process's own, which a nil Env or empty Dir
// would pass on. A call without them is a bug, and panics. On Windows the
// standard library still reads PATHEXT, and adds this process's SYSTEMROOT
// when env lacks it.
func Command(ctx context.Context, program string, args, env []string, dir string) *exec.Cmd {
	if !filepath.IsAbs(program) || !filepath.IsAbs(dir) || env == nil {
		panic("base.Command needs an absolute program and directory and a built environment")
	}
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Env, cmd.Dir = env, dir
	return cmd
}
