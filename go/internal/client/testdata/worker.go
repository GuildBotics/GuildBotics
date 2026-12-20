// Fake the installed worker without connecting to a Hub.
package main

import (
	"os"
	"path/filepath"
	"syscall"
)

func main() {
	root := os.Getenv("USERPROFILE")
	console, _, _ := syscall.NewLazyDLL("kernel32.dll").NewProc("GetConsoleWindow").Call()
	if console != 0 || os.Getenv("GUILDBOTICS_HOME") != root || os.Getenv("GUILDBOTICS_SERVER_PORT") != "23456" || len(os.Args) != 2 || os.Args[1] != "runner" {
		os.Exit(77)
	}
	path := filepath.Join(root, "calls")
	data, _ := os.ReadFile(path)
	if err := os.WriteFile(path, append(data, 'x'), 0600); err != nil {
		panic(err)
	}
	switch len(data) {
	case 0:
		return
	case 1:
		os.Exit(19)
	}
	os.Exit(77)
}
