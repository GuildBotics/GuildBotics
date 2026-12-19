//go:build cgo && ((linux && amd64) || (darwin && arm64))

package main

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"guildbotics/go/internal/protocol"
)

// Exercise the shared CLI update and restart path with the runner's
// explicit credential so the test never opens the user's keychain.
func TestClientUpdatesForTheNativePlatformAndResumes(t *testing.T) {
	dir := t.TempDir()
	exe := built(t, dir)
	target := "x86_64-unknown-linux-gnu"
	if runtime.GOOS == "darwin" {
		target = "aarch64-apple-darwin"
	}
	identity := filepath.Join(dir, ".guildbotics", "identity")
	if err := os.MkdirAll(identity, 0o700); err != nil {
		t.Fatal(err)
	}
	// Run the real install command even after the updater replaces exe.
	if err := os.Link(exe, filepath.Join(dir, "installer")); err != nil {
		t.Fatal(err)
	}
	binary := []byte(`#!/bin/sh
if [ "$1" = install ]; then exec "$HOME/installer" "$@"; fi
echo "$1"
`)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/runner/health", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"version":"new"}`)
	})
	path := "/api/v1/runner/clients/" + target
	mux.HandleFunc("GET "+path, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"version":"new","target":%q,"sha256":%q}`, target, protocol.ClientDigest(binary))
	})
	mux.HandleFunc("GET "+path+"/binary", func(w http.ResponseWriter, _ *http.Request) { w.Write(binary) })
	server := httptest.NewServer(mux)
	defer server.Close()
	cmd := exec.CommandContext(t.Context(), exe, "runner", "--url", server.URL)
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + dir, "GUILDBOTICS_RUNNER_TOKEN=fixture", "PATH=/usr/bin:/bin", "LANGUAGE=en"}
	var log bytes.Buffer
	cmd.Stderr = &log
	if out, err := cmd.Output(); err != nil || string(out) != "runner\n" {
		t.Fatalf("resume: %q, %v\n%s", out, err, &log)
	}
	for _, unwanted := range []string{"Desktop copies", identity, "DELETE"} {
		if bytes.Contains(log.Bytes(), []byte(unwanted)) {
			t.Fatalf("update offered cleanup:\n%s", &log)
		}
	}
	for _, path := range []string{identity, filepath.Join(dir, ".guildbotics", "bin", "guildbotics")} {
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
	}
}
