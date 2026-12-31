// Command hub-accept serves AuthorizedKeysCommand on Windows.
package main

import (
	"os"

	"guildbotics/go/cmd/hub-accept/internal/accept"
)

func main() {
	if !accept.Run(os.Args[1:]) {
		os.Exit(1)
	}
}
