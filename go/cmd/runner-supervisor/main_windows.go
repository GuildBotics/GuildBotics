// Command runner-supervisor is the windowless scheduled-task entry point.
package main

import (
	"errors"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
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
	// The elevated task must not resolve Git, load modules or place
	// temporary files using user-controlled paths.
	var workerEnv []string
	if windows.GetCurrentProcessToken().IsElevated() {
		programs, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
		if err != nil {
			os.Exit(1)
		}
		if strings.EqualFold(root, filepath.Join(programs, "GuildBotics", "WindowsCI")) {
			system, err := windows.GetSystemDirectory()
			if err != nil {
				os.Exit(1)
			}
			computer, err := os.Hostname()
			if err != nil {
				os.Exit(1)
			}
			win := filepath.Dir(system)
			ps := filepath.Join(system, "WindowsPowerShell", "v1.0")
			temp := filepath.Join(root, "temp")
			workerEnv = []string{
				"PATH=" + strings.Join([]string{system, filepath.Join(programs, "Git", "cmd"), ps}, ";"),
				"COMPUTERNAME=" + computer, "SystemRoot=" + win, "windir=" + win, "SystemDrive=" + filepath.VolumeName(system),
				"ProgramFiles=" + programs, "ComSpec=" + filepath.Join(system, "cmd.exe"),
				"PATHEXT=.COM;.EXE;.BAT;.CMD", "PSModulePath=" + filepath.Join(ps, "Modules"),
				"TEMP=" + temp, "TMP=" + temp, "USERPROFILE=" + root, "LOCALAPPDATA=" + root, "APPDATA=" + root,
				"GUILDBOTICS_HOME=" + root, "GUILDBOTICS_SERVER_PORT=" + os.Args[1],
			}
		}
	}
	for delay := time.Second; ; {
		if _, err := os.Stat(stopped); err == nil {
			return
		} else if !os.IsNotExist(err) {
			os.Exit(1)
		}
		start := time.Now()
		cmd := exec.Command(exe, "runner")
		if workerEnv != nil {
			cmd.Env, cmd.Dir = workerEnv, root
		}
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW, HideWindow: true}
		err := cmd.Run()
		exit, exited := errors.AsType[*exec.ExitError](err)
		if workerEnv != nil {
			again, err := finishUpdate(exe, exited && exit.ExitCode() == 78)
			if err != nil {
				os.Exit(1)
			}
			if again {
				continue
			}
		}
		if exited && exit.ExitCode() == 77 {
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

// Keep a link to the previous worker until the new one has authenticated,
// opened its runtime and acquired the runner lock. An early exit restores
// the old image. Only the protected task calls this after its child exits.
func finishUpdate(exe string, staged bool) (bool, error) {
	previous := exe + ".previous"
	if info, err := os.Stat(previous); err == nil {
		current, err := os.Stat(exe)
		if err == nil && os.SameFile(info, current) {
			return false, os.Remove(previous)
		}
		return false, os.Rename(previous, exe)
	} else if !os.IsNotExist(err) {
		return false, err
	}
	if !staged {
		return false, nil
	}
	if err := os.Link(exe, previous); err != nil {
		return false, err
	}
	if err := os.Rename(exe+".next.exe", exe); err != nil {
		return false, errors.Join(err, os.Remove(previous))
	}
	return true, nil
}
