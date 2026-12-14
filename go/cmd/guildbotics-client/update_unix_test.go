//go:build cgo && ((linux && amd64) || (darwin && arm64))

package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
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
	binary := []byte("#!/bin/sh\necho \"$1\"\n")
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
	if out, err := cmd.Output(); err != nil || string(out) != "runner\n" {
		t.Fatalf("resume: %q, %v", out, err)
	}
}
