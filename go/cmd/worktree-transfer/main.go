// Command worktree-transfer is a test helper, not a product command: it
// prints the client export of the directory named by its argument, as
// tests/integration/test_worktree_transfer.py checks the guest rebuilds it.
package main

import (
	"encoding/json/v2"
	"fmt"
	"os"
	"os/exec"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/environment"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	if len(os.Args) != 2 {
		return fmt.Errorf("usage: %s <directory>", os.Args[0])
	}
	program, err := exec.LookPath("git")
	if err != nil {
		return err
	}
	git := base.IsolatedGit{Program: program, Env: []string{"PATH=" + os.Getenv("PATH")}}
	worktree, err := environment.NewWorktreeCopy(os.Args[1], "/work", []string{".git", ".guildbotics"}, "")
	if err != nil {
		return err
	}
	upload, err := environment.CaptureWorktreeUpload(git, os.TempDir(), worktree)
	if err != nil {
		return err
	}
	data, err := json.Marshal(upload)
	if err != nil {
		return err
	}
	_, err = os.Stdout.Write(append(data, '\n'))
	return err
}
