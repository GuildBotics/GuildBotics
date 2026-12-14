//go:build unix

package client

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"guildbotics/go/internal/protocol"
)

func TestConcurrentCallsDownloadOnceThenResumeAndFailuresDoNotReplace(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "guildbotics")
	const version = "0.1.0+aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	binary := []byte("#!/bin/sh\nif [ \"$1\" = version ]; then echo " + version + "; else printf '%s\\n' \"$*\"; fi\n")
	var calls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"version":%q}`, version)
	})
	mux.HandleFunc("GET /clients/aarch64-apple-darwin", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"version":%q,"target":"aarch64-apple-darwin","sha256":%q}`, version, protocol.ClientDigest(binary))
	})
	mux.HandleFunc("GET /clients/aarch64-apple-darwin/binary", func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Write(binary)
	})
	mux.HandleFunc("GET /clients/bad", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"version":%q,"target":"bad","sha256":"incorrect"}`, version)
	})
	mux.HandleFunc("GET /clients/bad/binary", func(w http.ResponseWriter, _ *http.Request) { w.Write(binary) })
	server := httptest.NewServer(mux)
	defer server.Close()
	owner := &OwnerClient{http: newHTTP(), origin: server.URL, token: "fixture", language: "en"}
	old := []byte("#!/bin/sh\necho old\n")
	if err := replaceExecutable(exe, old); err != nil {
		t.Fatal(err)
	}
	entries := []string{"PATH=/usr/bin:/bin"}
	var wg sync.WaitGroup
	results, errs := make([]string, 2), make([]error, 2)
	for i := range 2 {
		wg.Go(func() {
			results[i], errs[i] = prepareAt(t.Context(), owner, exe, "old", updateTarget("darwin/arm64"), entries, &strings.Builder{})
		})
	}
	wg.Wait()
	for i := range 2 {
		if results[i] != exe || errs[i] != nil {
			t.Fatal(results[i], errs[i])
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("downloaded %d times", calls.Load())
	}
	output, err := exec.Command(exe, "run", "original", "argument").Output()
	if err != nil || strings.TrimSpace(string(output)) != "run original argument" {
		t.Fatal(string(output), err)
	}
	if updated, err := prepareAt(t.Context(), owner, exe, "old.dev", "test", entries, &strings.Builder{}); updated != "" || err != nil {
		t.Fatal(updated, err)
	}
	if err := replaceExecutable(exe, old); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareAt(t.Context(), owner, exe, "old", "bad", entries, &strings.Builder{}); err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatal(err)
	}
	if _, err := prepareAt(t.Context(), owner, exe, "old", "missing", entries, &strings.Builder{}); err == nil {
		t.Fatal("a missing release updated")
	}
	if data, _ := os.ReadFile(exe); string(data) != string(old) {
		t.Fatal(string(data))
	}
}
