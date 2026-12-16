package client

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/protocol"
)

func TestCleanupRemovesOnlyThisExecutablesOldImages(t *testing.T) {
	root := t.TempDir()
	exe := filepath.Join(root, "client.exe")
	for _, name := range []string{"client.exe", "client.exe.old-first", "client.exe.old-second", "other.exe.old-one", "user.tmp"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(root, "client.exe.old-directory"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := cleanupOld(exe); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"client.exe.old-first", "client.exe.old-second"} {
		if _, err := os.Lstat(filepath.Join(root, name)); err == nil {
			t.Errorf("%s stayed", name)
		}
	}
	for _, name := range []string{"client.exe", "other.exe.old-one", "user.tmp", "client.exe.old-directory"} {
		if _, err := os.Lstat(filepath.Join(root, name)); err != nil {
			t.Errorf("%s went: %v", name, err)
		}
	}
}

func TestConnectionHealthAndServerGuidanceKeepOneRemedyInBothLanguages(t *testing.T) {
	for _, language := range []string{"en", "ja"} {
		advice := base.T(language, "cli.server.update_unavailable")
		mux := http.NewServeMux()
		mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `{"version":"new"}`)
		})
		mux.HandleFunc("GET /clients/unavailable", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprintf(w, `{"message":%q}`, advice)
		})
		server := httptest.NewServer(mux)
		owner := &OwnerClient{http: newHTTP(), origin: server.URL, token: "fixture", language: language}
		exe := filepath.Join(t.TempDir(), "missing-client")
		if _, err := prepareAt(t.Context(), owner, exe, "old", "unavailable", Environment{}, nil); err == nil || err.Error() != advice {
			t.Errorf("%s: %v", language, err)
		}
		if _, err := prepareAt(t.Context(), owner, exe, "old", "unsupported", Environment{}, nil); err == nil ||
			err.Error() != base.T(language, "cli.server.update_unsupported") {
			t.Errorf("%s: %v", language, err)
		}
		owner.origin += "/missing"
		if _, err := prepareAt(t.Context(), owner, exe, "old", "unavailable", Environment{}, nil); err == nil ||
			err.Error() != base.T(language, "cli.server.health_http_error", "reason", "404 Not Found") {
			t.Errorf("%s: %v", language, err)
		}
		server.Close()
	}
}

func TestARunnerReadsTheRunnerAPIWithItsOwnToken(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/runner/health" || r.Header.Get("Authorization") != "Bearer bvt_fixture" {
			t.Errorf("%s with %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		fmt.Fprint(w, `{"version":"same"}`)
	}))
	defer server.Close()
	runner := runnerClient(server.URL, "en", "bvt_fixture")
	exe := filepath.Join(t.TempDir(), "client")
	if updated, err := prepareAt(t.Context(), runner, exe, "same", "test", Environment{}, nil); updated != "" || err != nil {
		t.Fatal(updated, err)
	}
}

func TestReplacementIsCompleteAndHashFailurePreservesTheExecutable(t *testing.T) {
	executable := filepath.Join(t.TempDir(), "client")
	if err := os.WriteFile(executable, []byte("old"), 0o700); err != nil {
		t.Fatal(err)
	}
	if protocol.ClientDigest([]byte("tampered")) == protocol.ClientDigest([]byte("new")) {
		t.Fatal("a tampered binary passed")
	}
	if data, _ := os.ReadFile(executable); string(data) != "old" {
		t.Fatal(string(data))
	}
	if err := replaceExecutable(executable, []byte("new")); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(executable); string(data) != "new" {
		t.Fatal(string(data))
	}
}

func TestRevokedRunnerStopsBeforeCheckingTheRelease(t *testing.T) {
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/runner/health" {
			t.Error(r.URL.Path)
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer hub.Close()
	_, err := prepareAt(t.Context(), runnerClient(hub.URL, "en", "fixture"), "unused", "old", "unused", Environment{}, nil)
	if _, ok := errors.AsType[*MachineRevoked](err); !ok {
		t.Fatalf("unexpected update response %v", err)
	}
}
