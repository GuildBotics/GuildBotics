// Command guildbotics is the Hub's server and CLI.
package main

import (
	"os"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/hubcli"
)

func main() {
	if code, ok := branvil.RunUpstreamAskpass(os.Args[1:], os.Getenv, os.Stdout); ok {
		os.Exit(code)
	}
	os.Exit(hubcli.Run(os.Args[1:], os.Stdout, os.Stderr))
}
