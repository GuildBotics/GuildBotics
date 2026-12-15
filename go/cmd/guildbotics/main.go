// Command guildbotics is the Hub's server and CLI.
package main

import (
	"os"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/hubcli"
)

func main() {
	base.ProtectNewFiles()
	base.HoldSourceTree()
	if code, ok := branvil.RunUpstreamAskpass(os.Args[1:], os.Getenv, os.Stdout); ok {
		os.Exit(code)
	}
	os.Exit(hubcli.Run(os.Args[1:], os.Stdout, os.Stderr))
}
