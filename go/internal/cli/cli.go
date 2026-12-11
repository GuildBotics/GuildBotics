// Package cli ports the commands both the Hub and client builds have.
package cli

import (
	"context"
	"fmt"
	"io"
	"os"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/client"
)

// Run runs the shared commands and returns the exit code.
func Run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "member" {
		cwd, _ := os.Getwd()
		return client.RunMember(context.Background(), args[1:], stdin, stdout, stderr, client.Environment{Lookup: os.LookupEnv, Entries: os.Environ(), Cwd: cwd})
	}
	if len(args) == 1 && args[0] == "version" {
		fmt.Fprintln(stdout, base.BuildVersion())
		return 0
	}
	return 2
}
