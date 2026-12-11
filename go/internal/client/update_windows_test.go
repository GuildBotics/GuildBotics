package client

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWindowsReplacesARunningImage(t *testing.T) {
	const probe = "GB_TEST_RUNNING_CLIENT"
	if marker := os.Getenv(probe); marker != "" {
		if err := os.WriteFile(marker, []byte("running"), 0o600); err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			if _, err := os.Stat(marker); err != nil {
				break
			}
		}
		return
	}
	directory := t.TempDir()
	exe := filepath.Join(directory, "client.exe")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, data, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(directory, "running")
	child := exec.Command(exe, "-test.run=^TestWindowsReplacesARunningImage$")
	child.Env = append(os.Environ(), probe+"="+marker)
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(marker); err == nil {
			break
		}
	}
	if _, err := os.Stat(marker); err != nil {
		_ = child.Process.Kill()
		_ = child.Wait()
		t.Fatal("client did not start")
	}
	replaced := replaceExecutable(exe, data)
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if err := child.Wait(); err != nil {
		t.Fatal(err)
	}
	if replaced != nil {
		t.Fatal(replaced)
	}
	if written, _ := os.ReadFile(exe); string(written) != string(data) {
		t.Fatal("the image was not replaced")
	}
	backups := func() []string {
		entries, _ := os.ReadDir(directory)
		var found []string
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), "client.exe.old-") {
				found = append(found, filepath.Join(directory, entry.Name()))
			}
		}
		return found
	}
	previous := backups()
	if len(previous) != 1 {
		t.Fatal(previous)
	}
	if err := replaceExecutable(exe, data); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(previous[0]); err == nil {
		t.Fatal("the earlier image stayed")
	}
	if len(backups()) != 1 {
		t.Fatal(backups())
	}
}
