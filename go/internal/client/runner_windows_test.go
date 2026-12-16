package client

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The real installer, remover and decoded supervisor run against stubbed task and
// process cmdlets (runner-tests.ps1), registering no task.
func TestWindowsTaskReplacementAndSupervisorExecute(t *testing.T) {
	temp := t.TempDir()
	stub := filepath.Join(temp, "runner ' 東京.ps1")
	log := filepath.Join(temp, "calls.txt")
	if err := os.WriteFile(stub, []byte("[IO.File]::AppendAllText($env:RUNNER_TEST_LOG, ($args[0] + ':' + $env:GUILDBOTICS_SERVER_PORT + ':' + $env:GUILDBOTICS_HOME + [Environment]::NewLine), [Text.UTF8Encoding]::new($false))\nWrite-Error 'fixture stderr' -ErrorAction Continue\nif ((Get-Content -LiteralPath $env:RUNNER_TEST_LOG).Count -eq 1) { exit 0 }; exit 19\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(temp, "home ' 東京")
	installer := filepath.Join(temp, "install.ps1")
	if err := os.WriteFile(installer, []byte(serviceScript(stub, 7878, root)), 0o600); err != nil {
		t.Fatal(err)
	}
	remover := filepath.Join(temp, "remove.ps1")
	if err := os.WriteFile(remover, []byte(runnerTaskScript(7878, "")), 0o600); err != nil {
		t.Fatal(err)
	}
	harness, err := os.ReadFile("runner-tests.ps1")
	if err != nil {
		t.Fatal(err)
	}
	harnessPath := filepath.Join(temp, "harness.ps1")
	if err := os.WriteFile(harnessPath, harness, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", harnessPath)
	cmd.Env = append(os.Environ(), "RUNNER_TEST_INSTALLER="+installer, "RUNNER_TEST_REMOVER="+remover, "RUNNER_TEST_STUB="+stub, "RUNNER_TEST_LOG="+log)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	calls, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(string(calls), "\r\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("%q", calls)
	}
	for _, line := range lines {
		if strings.TrimRight(line, "\r") != "runner:7878:"+root {
			t.Errorf("%q", line)
		}
	}
}
