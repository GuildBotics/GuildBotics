// Command guildbotics is the Hub's server and CLI.
package main

import (
	"os"

	"guildbotics/go/internal/cli"
)

func main() {
	os.Exit(cli.Run(os.Args[1:], os.Stdout))
}
