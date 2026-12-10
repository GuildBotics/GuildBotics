// Command guildbotics is the Hub's server and CLI.
package main

import (
	"os"

	"guildbotics/go/internal/hubcli"
)

func main() {
	os.Exit(hubcli.Run(os.Args[1:], os.Stdout, os.Stderr))
}
