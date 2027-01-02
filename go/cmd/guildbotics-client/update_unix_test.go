//go:build cgo && ((linux && amd64) || (darwin && arm64))

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"guildbotics/go/internal/base"
)

func TestClientUpdatesForTheNativePlatformAndResumes(t *testing.T) {
	installer := built(t, t.TempDir())
	digest := func(t *testing.T, file *os.File) string {
		t.Helper()
		h := sha256.New()
		if _, err := io.Copy(h, file); err != nil {
			t.Fatal(err)
		}
		return string(h.Sum(nil))
	}
	image := func(t *testing.T, path string) string {
		t.Helper()
		file, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		return digest(t, file)
	}
	original := image(t, installer)
	target := "x86_64-unknown-linux-gnu"
	if runtime.GOOS == "darwin" {
		target = "aarch64-apple-darwin"
	}
	const health = "/api/v1/runner/health"
	path := "/api/v1/runner/clients/" + target
	// Each process gets its own installation directory, even when updating
	// the same executable. The original client performs the real install.
	binary := []byte(`#!/bin/sh
case "$1" in
    install) exec "$INSTALLER" "$@" ;;
    version) echo new ;;
    *) printf '%s\n' "$@" ;;
esac
`)
	start := func(t *testing.T, mux *http.ServeMux) (string, func(string) *exec.Cmd) {
		t.Helper()
		exe := filepath.Join(t.TempDir(), "client")
		if err := os.Link(installer, exe); err != nil {
			t.Fatal(err)
		}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer fixture" || r.Method != "GET" {
				t.Errorf("unauthenticated or unexpected request to %s", r.URL.Path)
			}
			mux.ServeHTTP(w, r)
		}))
		t.Cleanup(server.Close)
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		t.Cleanup(cancel)
		return exe, func(lang string) *exec.Cmd {
			home := t.TempDir()
			cmd := exec.CommandContext(ctx, exe, "runner", "--url", server.URL)
			cmd.Dir = home
			cmd.Env = []string{"HOME=" + home, "INSTALLER=" + installer, "PATH=/usr/bin:/bin", "LANGUAGE=" + lang,
				"GUILDBOTICS_RUNNER_TOKEN=fixture", "GUILDBOTICS_RUNNER_URL=invalid"}
			return cmd
		}
	}
	release := func(mux *http.ServeMux, data []byte) *atomic.Int32 {
		var downloads atomic.Int32
		mux.HandleFunc(path, func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(w, `{"version":"new","target":%q,"sha256":"%x"}`, target, sha256.Sum256(binary))
		})
		mux.HandleFunc(path+"/binary", func(w http.ResponseWriter, _ *http.Request) {
			downloads.Add(1)
			w.Write(data)
		})
		return &downloads
	}
	newVersion := func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"version":"new"}`) }
	t.Run("concurrent", func(t *testing.T) {
		mux := http.NewServeMux()
		var requests atomic.Int32
		both := make(chan struct{})
		mux.HandleFunc(health, func(w http.ResponseWriter, r *http.Request) {
			if requests.Add(1) == 2 {
				close(both)
			}
			select {
			case <-both:
				newVersion(w, r)
			case <-r.Context().Done():
			}
		})
		downloads := release(mux, binary)
		exe, command := start(t, mux)
		old, err := os.Open(exe)
		if err != nil {
			t.Fatal(err)
		}
		defer old.Close()
		var wg sync.WaitGroup
		for range 2 {
			cmd := command("en")
			identity := filepath.Join(cmd.Dir, ".guildbotics", "identity")
			if err := os.MkdirAll(identity, 0700); err != nil {
				t.Fatal(err)
			}
			wg.Go(func() {
				var log bytes.Buffer
				cmd.Stderr = &log
				if out, err := cmd.Output(); err != nil || string(out) != strings.Join(cmd.Args[1:], "\n")+"\n" {
					t.Errorf("resume: %q, %v\n%s", out, err, &log)
				}
				for _, unwanted := range []string{"Desktop copies", identity, "DELETE"} {
					if bytes.Contains(log.Bytes(), []byte(unwanted)) {
						t.Errorf("update offered cleanup:\n%s", &log)
					}
				}
				for _, file := range []string{identity, filepath.Join(cmd.Dir, ".guildbotics", "bin", "guildbotics")} {
					if _, err := os.Stat(file); err != nil {
						t.Error(err)
					}
				}
			})
		}
		wg.Wait()
		if downloads.Load() != 1 {
			t.Fatalf("downloaded %d times", downloads.Load())
		}
		info, err := os.Stat(exe)
		if err != nil || info.Mode().Perm() != 0755 {
			t.Fatal(info, err)
		}
		if data, err := os.ReadFile(exe); err != nil || !bytes.Equal(data, binary) {
			t.Fatal("installed bytes differ from the release", err)
		}
		if digest(t, old) != original {
			t.Fatal("overwrote the open image")
		}
	})
	t.Run("hash mismatch", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.HandleFunc(health, newVersion)
		downloads := release(mux, append(bytes.Clone(binary), '#'))
		exe, command := start(t, mux)
		cmd := command("en")
		out, err := cmd.CombinedOutput()
		if err == nil || cmd.ProcessState.ExitCode() != 1 || downloads.Load() != 1 || !bytes.Contains(out, []byte("sha256")) {
			t.Fatalf("downloaded %d times: %v %s", downloads.Load(), err, out)
		}
		if image(t, exe) != original {
			t.Fatal("failed update changed the executable")
		}
	})
	t.Run("revoked", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.HandleFunc(health, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401) })
		mux.HandleFunc("/", func(_ http.ResponseWriter, r *http.Request) { t.Error(r.URL.Path) })
		_, command := start(t, mux)
		cmd := command("en")
		if out, err := cmd.CombinedOutput(); err == nil || cmd.ProcessState.ExitCode() != 77 {
			t.Fatalf("%v: %s", err, out)
		}
	})
	t.Run("same version", func(t *testing.T) {
		version := exec.Command(installer, "version")
		version.Dir, version.Env = t.TempDir(), []string{"LANGUAGE=en"}
		current, err := version.Output()
		if err != nil {
			t.Fatal(err)
		}
		mux := http.NewServeMux()
		var checked atomic.Bool
		mux.HandleFunc(health, func(w http.ResponseWriter, _ *http.Request) {
			checked.Store(true)
			fmt.Fprintf(w, `{"version":%q}`, strings.TrimSpace(string(current)))
		})
		mux.HandleFunc("/", func(_ http.ResponseWriter, r *http.Request) { t.Error(r.URL.Path) })
		_, command := start(t, mux)
		cmd := command("en")
		// Stop at the runner's configuration, before a runtime download.
		data := t.TempDir()
		cmd.Env = append(cmd.Env, "GUILDBOTICS_CODE_HOST_DATA_DIR="+data)
		for _, root := range []string{data, filepath.Join(cmd.Dir, ".guildbotics", "runner")} {
			if err := os.MkdirAll(filepath.Join(root, "config.toml"), 0700); err != nil {
				t.Fatal(err)
			}
		}
		if out, err := cmd.CombinedOutput(); err == nil || !checked.Load() || !bytes.Contains(out, []byte(filepath.Join(data, "config.toml"))) {
			t.Fatalf("%v: %s", err, out)
		}
	})
	t.Run("development build", func(t *testing.T) {
		exe := filepath.Join(t.TempDir(), "dev")
		build := exec.Command("go", "build", "-ldflags", "-X guildbotics/go/internal/base.buildVersion=old.dev", "-o", exe, ".")
		if out, err := build.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { t.Error(r.URL.Path) }))
		defer server.Close()
		home := t.TempDir()
		missing := filepath.Join(home, "missing.toml")
		cmd := exec.CommandContext(t.Context(), exe, "runner", "--url", server.URL, "--config", missing)
		cmd.Dir, cmd.Env = home, []string{"HOME=" + home, "LANGUAGE=en", "GUILDBOTICS_RUNNER_TOKEN=fixture"}
		if out, err := cmd.CombinedOutput(); err == nil || !bytes.Contains(out, []byte(missing)) {
			t.Fatalf("%v: %s", err, out)
		}
	})
	t.Run("missing release", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.HandleFunc(health, newVersion)
		exe, command := start(t, mux)
		want := base.T("en", "cli.server.update_failed", "reason", "HTTP 404 Not Found")
		if out, err := command("en").CombinedOutput(); err == nil || string(out) != "Error: "+want+"\n" {
			t.Fatalf("%v: %s", err, out)
		}
		if image(t, exe) != original {
			t.Fatal("missing release replaced the client")
		}
	})
	for _, lang := range []string{"en", "ja"} {
		t.Run("guidance "+lang, func(t *testing.T) {
			advice := base.T(lang, "cli.server.update_unavailable")
			mux := http.NewServeMux()
			mux.HandleFunc(health, newVersion)
			mux.HandleFunc(path, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusServiceUnavailable)
				fmt.Fprintf(w, `{"message":%q}`, advice)
			})
			_, command := start(t, mux)
			if out, err := command(lang).CombinedOutput(); err == nil || string(out) != "Error: "+advice+"\n" {
				t.Fatalf("%v: %s", err, out)
			}
		})
		t.Run("health "+lang, func(t *testing.T) {
			_, command := start(t, http.NewServeMux())
			want := base.T(lang, "cli.server.health_http_error", "reason", "404 Not Found")
			if out, err := command(lang).CombinedOutput(); err == nil || string(out) != "Error: "+want+"\n" {
				t.Fatalf("%v: %s", err, out)
			}
		})
	}
}
