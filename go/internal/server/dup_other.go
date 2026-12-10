//go:build !darwin && !linux

package server

// Windows keeps stdout: a child there inherits only what it is given.
func stdoutToStderr() error { return nil }
