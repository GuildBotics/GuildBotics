// Command worktree-list is a test helper, not a product command: it prints
// the host selection of the directory named by its first argument, leaving
// out the relative paths that follow, as
// tests/integration/test_worktree_transfer.py checks the guest copies it.
package main

import (
	"encoding/json/v2"
	"fmt"
	"os"
	"os/exec"

	"guildbotics/go/internal/base"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	if len(os.Args) < 2 {
		return fmt.Errorf("usage: %s <directory> [excluded...]", os.Args[0])
	}
	program, err := exec.LookPath("git")
	if err != nil {
		return err
	}
	git := base.IsolatedGit{Program: program, Env: []string{"PATH=" + os.Getenv("PATH")}}
	manifest, err := base.ListWorktree(git, os.Args[1], os.Args[2:])
	if err != nil {
		return err
	}
	data, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	_, err = os.Stdout.Write(data)
	return err
}
