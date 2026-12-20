// Fake the installed worker without connecting to a Hub.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "version" {
		fmt.Println("new")
		return
	}
	root := os.Getenv("USERPROFILE")
	if os.Getenv("GUILDBOTICS_SERVER_PORT") == "23457" {
		if os.Args[1] == "runner" {
			job := exec.Command(os.Args[0], "job")
			job.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
			if err := job.Start(); err != nil {
				panic(err)
			}
		} else {
			tmp := filepath.Join(root, "starting")
			if err := os.WriteFile(tmp, []byte(fmt.Sprint(os.Getppid(), os.Getpid())), 0600); err != nil {
				panic(err)
			}
			if err := os.Rename(tmp, filepath.Join(root, "ready")); err != nil {
				panic(err)
			}
		}
		// Neither process should exit just because the other did.
		time.Sleep(time.Minute)
		return
	}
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
