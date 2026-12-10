package server

import "golang.org/x/sys/unix"

// Linux on arm64 has no dup2, only dup3, which refuses equal descriptors.
func stdoutToStderr() error { return unix.Dup3(unix.Stderr, unix.Stdout, 0) }
