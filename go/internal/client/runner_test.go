package client

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config/keychain"
	"guildbotics/go/internal/runner"
)

func TestTheUpdateGoesToTheServerTheRunnerClaimsFrom(t *testing.T) {
	for args, want := range map[string]string{"": "http://127.0.0.1:7878", "http://127.0.0.1:9000/": "http://127.0.0.1:9000"} {
		if got, err := runnerServer(args, 7878); err != nil || got != want {
			t.Errorf("%q: %q %v", args, got, err)
		}
	}
	for _, refused := range []string{"http://127.0.0.1:9000/path", "ftp://127.0.0.1", "http://u:p@host"} {
		if _, err := runnerServer(refused, 7878); err == nil {
			t.Error(refused)
		}
	}
}

func TestLinuxAcceptsEnrollmentAndReportsInaccessibleKVM(t *testing.T) {
	if systemd, err := joinPlatform("linux", "en", func() error { return nil }); err != nil || !systemd {
		t.Fatal(systemd, err)
	}
	for _, language := range []string{"en", "ja"} {
		_, err := joinPlatform("linux", language, func() error {
			return &os.PathError{Op: "open", Path: "/dev/kvm", Err: os.ErrPermission}
		})
		if err == nil || !strings.Contains(err.Error(), "/dev/kvm") || strings.Contains(err.Error(), "cli.server.") {
			t.Errorf("%s: %v", language, err)
		}
		linger := base.T(language, "cli.server.runner_linger_failed")
		if !strings.Contains(linger, "loginctl enable-linger") || strings.Contains(linger, "cli.server.") {
			t.Errorf("%s: %q", language, linger)
		}
	}
}

func TestSystemdStartsAtLoginAndRestartsWithoutACredential(t *testing.T) {
	unit, ok := serviceUnit(`/home/runner/space 東京 "$%"\guildbotics`, 7878, "/home/runner/data $%",
		"/home/runner/.guildbotics/runner/guildbotics-runner-7878 %.cred")
	if !ok {
		t.Fatal("no unit")
	}
	for _, setting := range []string{
		"After=hub-forward.service",
		"WantedBy=default.target",
		"Restart=always",
		"RestartSec=15",
		`Environment="GUILDBOTICS_SERVER_PORT=7878"`,
		`Environment="GUILDBOTICS_HOME=/home/runner/data $%%"`,
		`ExecStart=/usr/bin/env -- "/home/runner/space 東京 \"$$%%\"\\guildbotics" runner`,
		"LoadCredentialEncrypted=guildbotics-runner:/home/runner/.guildbotics/runner/guildbotics-runner-7878 %%.cred\n",
	} {
		if !strings.Contains(unit, setting) {
			t.Errorf("%s\n%s", setting, unit)
		}
	}
	for _, absent := range []string{"--token", "GUILDBOTICS_RUNNER_TOKEN=", "bvt_"} {
		if strings.Contains(unit, absent) {
			t.Errorf("%s", absent)
		}
	}
	const fine, bad = "/tmp", "/tmp/bad\npath"
	if _, ok := serviceUnit(bad, 7878, fine, fine); ok {
		t.Error("a control character in the executable")
	}
	if _, ok := serviceUnit(fine, 7878, fine, bad); ok {
		t.Error("a control character in the credential")
	}
}

func TestTheLinuxServiceReadsSystemdCredentialsAndNeverTheKeychain(t *testing.T) {
	credentials := t.TempDir()
	keychainRead := func() (string, bool, error) { t.Fatal("keychain read"); return "", false, nil }
	if token, found, err := stored(true, credentials, keychainRead); err != nil || found {
		t.Fatal(token, found, err)
	}
	if token, found, err := stored(true, "", keychainRead); err != nil || found {
		t.Fatal(token, found, err)
	}
	if err := os.WriteFile(filepath.Join(credentials, runnerService), []byte("bvt_fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if token, found, err := stored(true, credentials, keychainRead); err != nil || !found || token != "bvt_fixture" {
		t.Fatal(token, found, err)
	}
	if token, found, err := stored(false, credentials, func() (string, bool, error) { return "bvt_keychain", true, nil }); err != nil || !found || token != "bvt_keychain" {
		t.Fatal(token, found, err)
	}
}

func TestRunnerKeychainFailuresStopServing(t *testing.T) {
	for _, tc := range []struct {
		readErr error
		want    string
	}{
		{nil, base.T("ja", "cli.server.runner_join_required")},
		{keychain.ErrLocked, keychain.ErrLocked.Error()},
	} {
		m := keychainMachine(t, tc.readErr)
		code, err := ServeRunner(t.Context(), runner.Options{Config: filepath.Join(m.Env.Cwd, "missing")}, m)
		if code != 1 || err == nil || err.Error() != tc.want {
			t.Fatalf("%d: %v", code, err)
		}
	}
}

func TestRunnerDoesNotReadUnneededCredentials(t *testing.T) {
	m := keychainMachine(t, nil)
	m.Keychain = func(string, string) keychain.Item { t.Fatal("unneeded credential"); return nil }
	for _, o := range []runner.Options{
		{Token: "fixture"},
		{Command: runner.Command{Kind: runner.Doctor}},
		{Command: runner.Command{Kind: runner.Pull, Image: "test:latest"}},
	} {
		o.Config = filepath.Join(m.Env.Cwd, "missing")
		if code, err := ServeRunner(t.Context(), o, m); code != 1 || !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%v: %d, %v", o.Command, code, err)
		}
	}
}
