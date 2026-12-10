// Package cli ports the commands both the Hub and client builds have.
package cli

import (
	"fmt"
	"io"

	"guildbotics/go/internal/base"
)

// Run runs the command line args and returns the exit code. `version` is
// the one command so far; any other arguments are a usage error (2).
func Run(args []string, stdout io.Writer) int {
	if len(args) == 1 && args[0] == "version" {
		fmt.Fprintln(stdout, base.BuildVersion())
		return 0
	}
	return 2
}
