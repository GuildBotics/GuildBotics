//go:build unix && (!darwin || cgo)

package client

import (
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
