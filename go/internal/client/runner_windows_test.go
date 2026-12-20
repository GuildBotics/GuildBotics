package client

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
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
	cmd.Env = append(os.Environ(), "RUNNER_TEST_INSTALLER="+script("join"), "RUNNER_TEST_REFRESH="+script("refresh"), "RUNNER_TEST_REMOVE="+script("remove"), "RUNNER_TEST_STUB="+stub, "RUNNER_TEST_ROOT="+root)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, err := os.Stat(stop); !os.IsNotExist(err) {
		t.Fatal("re-enrollment kept stop marker", err)
	}
}

func TestWindowsSupervisorStopsUntilReenrollment(t *testing.T) {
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
