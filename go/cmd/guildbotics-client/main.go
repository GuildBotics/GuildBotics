// Command guildbotics-client is the CLI of Windows, Linux and macOS clients, built as guildbotics[.exe].
package main

import (
	"os"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/cli"
)

func main() {
	base.ProtectNewFiles()
	os.Exit(cli.RunClient(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
