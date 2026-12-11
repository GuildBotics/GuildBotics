// Package cli ports the commands both the Hub and client builds have.
package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/client"
)

// Run runs the shared commands and returns the exit code.
func Run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "member" {
		cwd, _ := os.Getwd()
		git, _ := exec.LookPath("git")
		return client.RunMember(context.Background(), args[1:], stdin, stdout, stderr, client.Environment{Lookup: os.LookupEnv, Entries: os.Environ(), Cwd: cwd, Git: git})
	}
	if len(args) == 2 && args[0] == "git-credential" {
		// Read whole before anything else, as Git closes it.
		input, err := client.ReadGitCredential(stdin)
		if err == nil {
			cwd, _ := os.Getwd()
			err = client.RunGitCredential(context.Background(), args[1], input, stdout, stderr, client.Environment{Lookup: os.LookupEnv, Entries: os.Environ(), Cwd: cwd})
		}
		if err != nil {
			fmt.Fprintln(stderr, "Error: "+err.Error())
			return 1
		}
		return 0
	}
	if len(args) == 1 && args[0] == "version" {
		fmt.Fprintln(stdout, base.BuildVersion())
		return 0
	}
	return 2
}
