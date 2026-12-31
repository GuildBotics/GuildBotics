package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestWindowsForwardSetup(t *testing.T) {
	// TEMP can hold an 8.3 name, whose ~ the setup refuses in a path.
	sandbox, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", "setup-tests.ps1", sandbox)
	cmd.Env = os.Environ()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
