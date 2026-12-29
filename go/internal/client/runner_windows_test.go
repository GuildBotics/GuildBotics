package client

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// PowerShell executes both entry points against task and process doubles.
func TestWindowsTaskReplacementAndSupervisorExecute(t *testing.T) {
	temp := t.TempDir()
	root := filepath.Join(temp, "home ' 東京")
	stub := filepath.Join(root, "bin", "guildbotics-runner.exe")
	stop := filepath.Join(root, "runner", "stopped-7878")
	if err := os.MkdirAll(filepath.Dir(stop), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stop, nil, 0600); err != nil {
		t.Fatal(err)
	}
	script := func(mode string) string {
		path := filepath.Join(temp, mode+".ps1")
		if err := os.WriteFile(path, []byte("\uFEFF"+serviceScript(stub, 7878, root, mode)), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", "runner-tests.ps1")
	cmd.Env = append(os.Environ(), "RUNNER_TEST_INSTALLER="+script("join"), "RUNNER_TEST_PROTECTED="+script("protected"), "RUNNER_TEST_PREFLIGHT="+script("preflight"), "RUNNER_TEST_REFRESH="+script("refresh"), "RUNNER_TEST_REMOVE="+script("remove"), "RUNNER_TEST_STUB="+stub, "RUNNER_TEST_ROOT="+root)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, err := os.Stat(stop); !os.IsNotExist(err) {
		t.Fatal("re-enrollment kept stop marker", err)
	}
}

func buildWindowsSupervisor(t *testing.T) (string, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "home ' 東京")
	for _, dir := range []string{"bin", "runner"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	exe := filepath.Join(root, "bin", "guildbotics-runner.exe")
	build := func(dest, path string, flags ...string) {
		args := append([]string{"build", "-o", dest}, flags...)
		cmd := exec.Command("go", append(args, path)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	build(exe, "../../cmd/runner-supervisor", "-ldflags", "-H windowsgui")
	build(filepath.Join(root, "bin", "guildbotics.exe"), "testdata/worker.go")
	return exe, root
}

func TestWindowsSupervisorStopsUntilReenrollment(t *testing.T) {
	exe, root := buildWindowsSupervisor(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	for i := 0; i < 2; i++ {
		cmd := exec.CommandContext(ctx, exe, "23456", root)
		cmd.Env = append(os.Environ(), "USERPROFILE="+root)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
		calls, err := os.ReadFile(filepath.Join(root, "calls"))
		if err != nil || string(calls) != "xxx" {
			t.Fatalf("%q %v", calls, err)
		}
	}
}

func TestWindowsSupervisorTerminationStopsWorkerAndJob(t *testing.T) {
	exe, root := buildWindowsSupervisor(t)
	cmd := exec.Command(exe, "23457", root)
	cmd.Env = append(os.Environ(), "USERPROFILE="+root)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Wait()
	defer cmd.Process.Kill()

	// The grandchild publishes both IDs only once it has started. Hold handles
	// across task termination so a recycled PID cannot satisfy the check.
	ready := filepath.Join(root, "ready")
	var worker, job uint32
	deadline := time.Now().Add(10 * time.Second)
	for {
		data, err := os.ReadFile(ready)
		if err == nil {
			if _, err := fmt.Sscan(string(data), &worker, &job); err != nil {
				t.Fatal(err)
			}
			break
		}
		// The rename can expose ready before Windows releases the handle.
		retryable := os.IsNotExist(err) || errors.Is(err, windows.ERROR_SHARING_VIOLATION)
		if !retryable || time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	fixture, err := os.Stat(filepath.Join(root, "bin", "guildbotics.exe"))
	if err != nil {
		t.Fatal(err)
	}
	var children []windows.Handle
	for _, pid := range []uint32{worker, job} {
		h, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_TERMINATE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
		if err != nil {
			t.Fatal(err)
		}
		defer windows.CloseHandle(h)
		// A PID could already have been reused before OpenProcess returned.
		var path [32768]uint16
		size := uint32(len(path))
		if err := windows.QueryFullProcessImageName(h, 0, &path[0], &size); err != nil {
			t.Fatal(err)
		}
		if image, err := os.Stat(windows.UTF16ToString(path[:size])); err != nil || !os.SameFile(fixture, image) {
			t.Fatalf("process %d is not the test worker: %v", pid, err)
		}
		defer func() {
			if state, err := windows.WaitForSingleObject(h, 0); err == nil && state == uint32(windows.WAIT_TIMEOUT) {
				windows.TerminateProcess(h, 1)
				windows.WaitForSingleObject(h, 3000)
			}
		}()
		if state, err := windows.WaitForSingleObject(h, 0); err != nil || state != uint32(windows.WAIT_TIMEOUT) {
			t.Fatalf("process %d not running before stop: %d, %v", pid, state, err)
		}
		children = append(children, h)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	for i, h := range children {
		if state, err := windows.WaitForSingleObject(h, 3000); err != nil || state != windows.WAIT_OBJECT_0 {
			t.Errorf("%s survived supervisor termination: %d, %v", []string{"worker", "job"}[i], state, err)
		}
	}
}
