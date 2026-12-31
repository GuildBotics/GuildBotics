//go:build unix

package base

import "os/exec"

// StartTree leaves process group creation and signals to the caller on Unix.
func StartTree(cmd *exec.Cmd) (func(), error) { return func() {}, cmd.Start() }
