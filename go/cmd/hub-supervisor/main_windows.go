// Command hub-supervisor runs one Windows Hub task without a console.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/windows"

	"guildbotics/go/internal/hubtask"
	"guildbotics/go/internal/taskprocess"
)

func main() {
	if len(os.Args) != 3 || !filepath.IsAbs(os.Args[2]) || !taskprocess.JoinJob() {
		os.Exit(1)
	}
	exe, err := os.Executable()
	if err != nil {
		os.Exit(1)
	}
	dir, checkout := filepath.Dir(exe), os.Args[2]
	name, args := "guildbotics", []string{"server", "start"}
	auto := os.Args[1] == "update"
	if auto {
		name += "-update"
		args = []string{"server", "hub-auto-update", "--checkout", checkout}
	} else if os.Args[1] != "hub" {
		os.Exit(1)
	}
	log, err := os.OpenFile(filepath.Join(dir, "logs", name+".log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		os.Exit(1)
	}
	defer log.Close()
	for {
		err := run(dir, checkout, args, log, auto)
		// A clean Hub stop belongs to the operator. A clean updater exit
		// means it has switched builds and needs to load the new image.
		if err == nil && !auto {
			return
		}
		if err != nil {
			fmt.Fprintln(log, time.Now().UTC(), err)
			if !auto {
				_ = os.WriteFile(filepath.Join(dir, "start-failed"), nil, 0600)
			}
		}
		time.Sleep(time.Minute)
	}
}

func run(dir, checkout string, args []string, log *os.File, auto bool) error {
	settings, err := hubtask.Read(dir)
	if err != nil {
		return err
	}
	for key, value := range settings.Env {
		if value == "" {
			err = os.Unsetenv(key)
		} else {
			err = os.Setenv(key, value)
		}
		if err != nil {
			return err
		}
	}
	cmd := exec.Command(filepath.Join(dir, "builds", "current.exe"), args...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = checkout, log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW, HideWindow: true}
	if auto {
		return cmd.Run()
	}
	_ = os.Remove(filepath.Join(dir, "start-failed"))
	pid := filepath.Join(dir, "hub.pid")
	if err := cmd.Start(); err != nil {
		return err
	}
	if err := os.WriteFile(pid, []byte(strconv.Itoa(cmd.Process.Pid)), 0600); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return err
	}
	defer os.Remove(pid)
	return cmd.Wait()
}
