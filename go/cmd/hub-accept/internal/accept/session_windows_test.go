package accept

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Stand in for sshd's post-auth child without an SSH service or another
// Windows account. A recycled PID in a snapshot must not close the session.
func TestWindowsForwardSession(t *testing.T) {
	if filepath.Base(os.Args[0]) == "sshd.exe" {
		_, _ = io.Copy(io.Discard, os.Stdin)
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "sshd.exe")
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), path, "-test.run=^TestWindowsForwardSession$")
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	started, _, err := session(cmd.Process.Pid)
	if err != nil || started == 0 {
		t.Fatal("missing monitor", err)
	}
	_, children, err := session(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range children {
		if int(c.pid) != cmd.Process.Pid {
			continue
		}
		stale := c
		stale.started--
		if stale.stop() || c.started != started || !c.stop() {
			t.Fatal("wrong child selected")
		}
		if cmd.Wait() == nil || cmd.ProcessState.ExitCode() != 1 {
			t.Fatal("session survived termination")
		}
		return
	}
	t.Fatal("missing session")
}
