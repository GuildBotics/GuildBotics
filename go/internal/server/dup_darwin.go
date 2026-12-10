package server

import "golang.org/x/sys/unix"

func stdoutToStderr() error { return unix.Dup2(unix.Stderr, unix.Stdout) }
