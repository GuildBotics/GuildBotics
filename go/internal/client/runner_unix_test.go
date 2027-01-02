//go:build unix

package client

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"guildbotics/go/internal/base"
)

func TestTheTokenIsEncryptedThroughStdinOrTheReasonIsReported(t *testing.T) {
	temp := t.TempDir()
	program := func(name, body string) string {
		path := filepath.Join(temp, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	at := func(path string) func(string) (string, error) {
		return func(name string) (string, error) {
			if name != "systemd-creds" {
				t.Fatalf("looked up %q", name)
			}
			return path, nil
		}
	}
	env := []string{"PATH=/usr/bin:/bin"}
	arguments := filepath.Join(temp, "arguments")
	encrypting := program("encrypting", "printf '%s ' \"$@\" > '"+arguments+"'\nprintf 'sealed:'\ncat")
	sealed, err := encrypt(t.Context(), at(encrypting), []byte("bvt_fixture"), "en", env)
	if err != nil || string(sealed) != "sealed:bvt_fixture" {
		t.Fatalf("%q %v", sealed, err)
	}
	if recorded, err := os.ReadFile(arguments); err != nil || strings.TrimSpace(string(recorded)) != "--user encrypt --name=guildbotics-runner - -" {
		t.Fatalf("%q %v", recorded, err)
	}
	refusing := program("refusing", "echo 'Unknown option --user' >&2\nexit 1")
	for _, language := range []string{"en", "ja"} {
		_, err := encrypt(t.Context(), at(refusing), []byte("probe"), language, env)
		expected := base.T(language, "cli.server.runner_credential_unavailable", "reason", "Unknown option --user")
		if err == nil || err.Error() != expected || !strings.Contains(expected, "systemd 256") || strings.Contains(expected, "cli.server.") {
			t.Errorf("%s: %v", language, err)
		}
	}
	if _, err := encrypt(t.Context(), at(filepath.Join(temp, "missing")), []byte("probe"), "en", env); err == nil || !strings.Contains(err.Error(), "systemd 256") {
		t.Fatal(err)
	}
}

func TestEnrollmentRefusesAnUnsupportedRunner(t *testing.T) {
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/-/guildbotics/api/machines/exchange" {
			t.Error(r.URL.Path)
		}
		io.WriteString(w, `{"token":"gbt_0123456789abcdef_fixture","roles":["owner","runner"],"runner":"bvt_fixture"}`)
	}))
	defer hub.Close()
	_, port, _ := strings.Cut(hub.URL, "127.0.0.1:")
	m, _ := enrollmentMachine(t, port)
	m.runnerTarget = &runnerTarget{}
	lookup := m.LookPath
	m.LookPath = func(name string) (string, error) {
		if name != "git" {
			t.Fatalf("unexpected program for unsupported runner: %s", name)
		}
		return lookup(name)
	}
	m.Open = func(string) { t.Fatal("opened a session after failed enrollment") }
	err := Enroll(t.Context(), m, strings.NewReader(strings.Repeat("x", 43)))
	if err == nil || err.Error() != base.T("en", "cli.server.runner_join_unsupported") {
		t.Fatal(err)
	}
}
