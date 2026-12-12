package client

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestLinuxReplacesTheImageWithoutModifyingOpenHandles(t *testing.T) {
	executable := filepath.Join(t.TempDir(), "guildbotics")
	if err := os.WriteFile(executable, []byte("original image"), 0o600); err != nil {
		t.Fatal(err)
	}
	open, err := os.Open(executable)
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()
	if err := replaceExecutable(executable, []byte("#!/bin/sh\nprintf updated\n")); err != nil {
		t.Fatal(err)
	}
	if original, err := io.ReadAll(open); err != nil || string(original) != "original image" {
		t.Fatal(string(original), err)
	}
	if info, err := os.Stat(executable); err != nil || info.Mode().Perm() != 0o755 {
		t.Fatal(info, err)
	}
	if output, err := exec.Command(executable).Output(); err != nil || string(output) != "updated" {
		t.Fatal(string(output), err)
	}
}
