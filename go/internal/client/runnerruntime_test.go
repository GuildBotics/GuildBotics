package client

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/protocol"
)

func TestLinuxRuntimeWithTamperedFirmwareInstallsNeitherFile(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /msb-linux-x86_64", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "verified fixture") })
	mux.HandleFunc("GET /libkrunfw-linux-x86_64.so", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "tampered") })
	release := basetest.ServeInMemory(t, mux)
	root := t.TempDir()
	files := linuxRuntime
	files[0].hash = protocol.ClientDigest([]byte("verified fixture"))
	err := prepareRuntimeFrom(t.Context(), root, "en", files, "http://release", release.Transport)
	if err == nil || err.Error() != base.T("en", "cli.server.runner_runtime_invalid") {
		t.Fatal(err)
	}
	for _, file := range files {
		if _, err := os.Stat(filepath.Join(root, file.path)); !os.IsNotExist(err) {
			t.Errorf("%s: %v", file.path, err)
		}
	}
}

func TestEachRuntimeRequiresBothPinnedFiles(t *testing.T) {
	for _, files := range [][2]runtimeAsset{windowsRuntime, linuxRuntime, macRuntime} {
		root := t.TempDir()
		if runtimeInstalled(root, files) {
			t.Fatal("an empty root is installed")
		}
		for _, file := range files {
			path := filepath.Join(root, file.path)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("untrusted"), 0o600); err != nil {
				t.Fatal(err)
			}
			if runtimeInstalled(root, files) {
				t.Errorf("%s", file.asset)
			}
			if len(file.hash) != 64 || !isHex(file.hash) {
				t.Errorf("%s: %q", file.asset, file.hash)
			}
		}
	}
	const hash = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	if !digestMatches([]byte("abc"), hash) || digestMatches([]byte("abd"), hash) {
		t.Fatal("sha256")
	}
}

func isHex(text string) bool {
	for _, c := range text {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}

func TestRunnerTargets(t *testing.T) {
	for platform, want := range map[string]runnerTarget{
		"windows/amd64": {"windows", windowsRuntime}, "linux/amd64": {"linux", linuxRuntime}, "darwin/arm64": {"darwin", macRuntime},
		"darwin/amd64": {}, "linux/arm64": {}, "windows/arm64": {},
	} {
		if got := targetFor(platform); got != want {
			t.Errorf("%s: %v", platform, got)
		}
	}
}
