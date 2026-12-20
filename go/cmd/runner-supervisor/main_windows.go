// Command runner-supervisor is the windowless scheduled-task entry point.
package main

import (
	"errors"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func main() {
	if len(os.Args) != 3 || !filepath.IsAbs(os.Args[2]) {
		os.Exit(1)
	}
	port, err := strconv.ParseUint(os.Args[1], 10, 16)
	if err != nil || port == 0 {
		os.Exit(1)
	}
	// Put ourselves in the job before starting any worker. Task termination
	// closes the sole handle even when Windows bypasses deferred cleanup.
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		os.Exit(1)
	}
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	_, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits)))
	if err != nil || windows.AssignProcessToJobObject(job, windows.CurrentProcess()) != nil {
		os.Exit(1)
	}
	root := os.Args[2]
	exe := filepath.Join(root, "bin", "guildbotics.exe")
	stopped := filepath.Join(root, "runner", "stopped-"+os.Args[1])
	if err := os.Setenv("GUILDBOTICS_HOME", root); err != nil {
		os.Exit(1)
	}
	if err := os.Setenv("GUILDBOTICS_SERVER_PORT", os.Args[1]); err != nil {
		os.Exit(1)
	}
	for delay := time.Second; ; {
		if _, err := os.Stat(stopped); err == nil {
			return
		} else if !os.IsNotExist(err) {
			os.Exit(1)
		}
		start := time.Now()
		cmd := exec.Command(exe, "runner")
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW, HideWindow: true}
		err := cmd.Run()
		if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.ExitCode() == 77 {
			if err := os.WriteFile(stopped, nil, 0600); err != nil {
				os.Exit(1)
			}
			return
		}
		var wait time.Duration
		wait, delay = retry(delay, time.Since(start), rand.N[time.Duration])
		time.Sleep(wait)
	}
}

// Jitter only the current wait. A healthy run resets the very next retry.
func retry(delay, uptime time.Duration, draw func(time.Duration) time.Duration) (wait, next time.Duration) {
	if uptime >= time.Minute {
		delay = time.Second
	}
	spread := delay / 5
	return min(time.Minute, delay-spread+draw(2*spread+1)), min(time.Minute, delay*2)
}
