//go:build !unix

package vm

// watchSigchld has nothing to watch without Unix signals.
func watchSigchld() (unwatch func()) { return func() {} }
