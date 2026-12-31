// A native image for the Windows script fixture. The source path travels
// with the image across copies and renames, just as it does in a Hub build.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

var source string

func main() {
	root := os.Getenv("FAKE_ROOT")
	holder := filepath.Join(root, "holder")
	args := strings.Join(os.Args[1:], " ")
	switch args {
	case "server hub-probe --source":
		fmt.Println(source)
	case "server hub-probe", "server hub-probe --ready":
		if pid, err := os.ReadFile(holder); err == nil {
			fmt.Print(string(pid))
		}
	case "server stop":
		if os.Remove(holder) != nil {
			os.Exit(1)
		}
	case "server start":
		exe, err := os.Executable()
		if err != nil {
			panic(err)
		}
		pid := filepath.Join(filepath.Dir(filepath.Dir(exe)), "hub.pid")
		for {
			data, err := os.ReadFile(pid)
			if err == nil && string(data) == fmt.Sprint(os.Getpid()) {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		fmt.Println("started", os.Getenv("GUILDBOTICS_SERVER_PORT"))
		if os.Getenv("FAIL_HUB_START") == "1" {
			os.Exit(1)
		}
	case "environment status --format json":
		fmt.Println(`{"snapshot":{"state":"ready"}}`)
	case "service status":
		fmt.Println(`{"server_running":true,"running":false}`)
	case "workspace current --format json":
		fmt.Println(`{"workspace":"fixture"}`)
	case "server hub-migration":
		fmt.Println(`{"manual_update_version":0,"instructions":null}`)
	case "hold":
		if os.WriteFile(filepath.Join(root, "mapped"), nil, 0600) != nil {
			os.Exit(1)
		}
		time.Sleep(5 * time.Minute)
	case "server hub-data upgrade":
		cmd := exec.Command(os.Getenv("GUILDBOTICS_TEST_BINARY"), "server", "hub-data", "upgrade", "--data-dir", filepath.Join(root, "live"))
		cmd.Env = append(os.Environ(), "GB_TEST_ROLE=upgrade-fixture")
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			os.Exit(1)
		}
	default:
		if strings.HasPrefix(args, "server hub-auto-update ") {
			cmd := exec.Command(os.Getenv("GUILDBOTICS_TEST_BINARY"), append(os.Args[1:], "--once")...)
			cmd.Env = append(os.Environ(), "GB_TEST_ROLE=guildbotics")
			cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
			if err := cmd.Run(); err != nil {
				os.Exit(1)
			}
		}
		if strings.HasPrefix(args, "server hub-releases ") {
			releases, err := os.ReadFile(filepath.Join(root, "releases"))
			if err != nil {
				panic(err)
			}
			fmt.Println(string(releases))
		}
		if len(os.Args) > 3 && os.Args[2] == "hub-data" && os.Args[3] == "backup" {
			if err := os.WriteFile(filepath.Join(os.Args[5], "manifest.json"), nil, 0600); err != nil {
				panic(err)
			}
		}
	}
}
