package accept

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// Run dispatches key lookups, forced commands and the session watcher.
func Run(args []string) bool {
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	port, err := strconv.Atoi(filepath.Base(filepath.Dir(exe)))
	if err != nil || port < 1 || port > 65535 {
		return false
	}
	h := helper{port: port}
	switch {
	case len(args) == 1:
		var shell string
		if k, err := registry.OpenKey(registry.LOCAL_MACHINE, "SOFTWARE\\OpenSSH", registry.QUERY_VALUE); err == nil {
			defer k.Close()
			shell, _, err = k.GetStringValue("DefaultShell")
			if err != nil && err != registry.ErrNotExist {
				return false
			}
		} else if err != registry.ErrNotExist {
			return false
		}
		h.command = forcedCommand(exe, filepath.Base(shell))
		h.startWatch = func(key, approval string) bool {
			parent := os.Getppid()
			started, _, err := session(parent)
			if err != nil || started == 0 {
				return false
			}
			cmd := exec.Command(exe, "watch", key, approval, strconv.Itoa(parent), strconv.FormatInt(started, 10))
			cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP}
			if cmd.Start() != nil {
				return false
			}
			return cmd.Process.Release() == nil
		}
		return h.command != "" && h.keys(args[0], os.Stdout)
	case len(args) == 2 && args[0] == "apply":
		return h.apply(args[1], os.Getenv("SSH_ORIGINAL_COMMAND"), os.Stdout)
	case len(args) == 5 && args[0] == "watch":
		pid, err := strconv.Atoi(args[3])
		if err != nil {
			return false
		}
		start, err := strconv.ParseInt(args[4], 10, 64)
		if err != nil || start <= 0 {
			return false
		}
		h.watch(pid, start, args[1], args[2])
		return true
	}
	return false
}

type child struct {
	pid     uint32
	started int64
}

// The SYSTEM monitor need not grant us a handle. Get its creation time
// and direct sshd children in one snapshot, including before authentication.
func session(parent int) (int64, []child, error) {
	var size uint32 = 1 << 20
	for {
		b := make([]byte, size)
		err := windows.NtQuerySystemInformation(windows.SystemProcessInformation, unsafe.Pointer(&b[0]), size, &size)
		if err == windows.STATUS_INFO_LENGTH_MISMATCH {
			size += 1 << 16
			continue
		}
		if err != nil {
			return 0, nil, err
		}
		var started int64
		var children []child
		for {
			p := (*windows.SYSTEM_PROCESS_INFORMATION)(unsafe.Pointer(&b[0]))
			if int(p.UniqueProcessID) == parent || int(p.InheritedFromUniqueProcessID) == parent {
				name := strings.ToLower(p.ImageName.String())
				if name == "sshd.exe" || name == "sshd-session.exe" {
					if int(p.UniqueProcessID) == parent {
						started = p.CreateTime
					} else {
						children = append(children, child{uint32(p.UniqueProcessID), p.CreateTime})
					}
				}
			}
			if p.NextEntryOffset == 0 {
				return started, children, nil
			}
			b = b[p.NextEntryOffset:]
		}
	}
}

func (h helper) watch(parent int, start int64, key, approval string) {
	revoked := false
	for {
		current, children, err := session(parent)
		if err != nil {
			time.Sleep(time.Second)
			continue
		}
		if current != start {
			return
		}
		if !revoked {
			if h.renew(key, approval) {
				continue
			}
			revoked = true
			// Let a concurrent role change return its grant before disconnecting.
			time.Sleep(time.Second)
			continue
		}
		for _, c := range children {
			if c.started >= start && c.stop() {
				return
			}
		}
		// Approval may have disappeared before the post-auth child existed.
		time.Sleep(100 * time.Millisecond)
	}
}

func (c child) stop() bool {
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_TERMINATE, false, c.pid)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(process)
	var created, exit, kernel, user windows.Filetime
	if windows.GetProcessTimes(process, &created, &exit, &kernel, &user) != nil || int64(created.HighDateTime)<<32|int64(created.LowDateTime) != c.started {
		return false
	}
	var token windows.Token
	if windows.OpenProcessToken(process, windows.TOKEN_QUERY, &token) != nil {
		return false
	}
	defer token.Close()
	owner, err := token.GetTokenUser()
	if err != nil {
		return false
	}
	self, err := windows.GetCurrentProcessToken().GetTokenUser()
	return err == nil && owner.User.Sid.Equals(self.User.Sid) && windows.TerminateProcess(process, 1) == nil
}
