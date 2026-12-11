package client

import (
	"encoding/base64"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/runner"
)

// runnerArgs reads `guildbotics runner` arguments with the variables lookup
// holds.
func runnerArgs(t *testing.T, lookup base.LookupEnv, args ...string) runner.Options {
	t.Helper()
	o, err := ParseRunnerArgs(args, lookup)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func noVariables(string) (string, bool) { return "", false }

func TestCredentialsAreRequiredOnlyForServingAndExplicitValuesWin(t *testing.T) {
	unneeded := func() (string, bool, error) { t.Fatal("unneeded keychain read"); return "", false, nil }
	for _, args := range [][]string{{"--token", "fixture"}, {"doctor"}, {"register", "test-runner"}, {"pull", "test:latest"}} {
		o := runnerArgs(t, noVariables, args...)
		if err := resolveToken(&o, "ja", unneeded); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	o := runnerArgs(t, noVariables)
	if err := resolveToken(&o, "ja", func() (string, bool, error) { return "fixture", true, nil }); err != nil || o.NeedsToken() {
		t.Fatalf("%v %+v", err, o)
	}
	for _, language := range []string{"en", "ja"} {
		o := runnerArgs(t, noVariables)
		err := resolveToken(&o, language, func() (string, bool, error) { return "", false, nil })
		expected := base.T(language, "cli.server.runner_join_required")
		if err == nil || err.Error() != expected || !strings.Contains(expected, "guildbotics runner join") || strings.Contains(expected, "cli.server.") {
			t.Fatalf("%s: %v", language, err)
		}
	}
	o = runnerArgs(t, noVariables)
	if err := resolveToken(&o, "en", func() (string, bool, error) { return "", false, errors.New("credential unavailable") }); err == nil || err.Error() != "credential unavailable" {
		t.Fatal(err)
	}
}

func TestTheUpdateGoesToTheServerTheRunnerClaimsFrom(t *testing.T) {
	for args, want := range map[string]string{"": "http://127.0.0.1:7878", "http://127.0.0.1:9000/": "http://127.0.0.1:9000"} {
		var flags []string
		if args != "" {
			flags = []string{"--url", args}
		}
		if got, err := runnerServer(runnerArgs(t, noVariables, flags...).URL, 7878); err != nil || got != want {
			t.Errorf("%q: %q %v", args, got, err)
		}
	}
	for _, refused := range []string{"http://127.0.0.1:9000/path", "ftp://127.0.0.1", "http://u:p@host"} {
		if _, err := runnerServer(runnerArgs(t, noVariables, "--url", refused).URL, 7878); err == nil {
			t.Error(refused)
		}
	}
}

func TestEnvironmentTokenBypassesTheKeychain(t *testing.T) {
	o := runnerArgs(t, func(name string) (string, bool) {
		if name == "GUILDBOTICS_RUNNER_TOKEN" {
			return "fixture", true
		}
		return "", false
	})
	if err := resolveToken(&o, "ja", func() (string, bool, error) { t.Fatal("explicit env token wins"); return "", false, nil }); err != nil {
		t.Fatal(err)
	}
}

func TestUnsupportedJoinExplainsThePlatformWithoutOpeningConsent(t *testing.T) {
	m := Machine{
		Env:  Environment{Lookup: func(name string) (string, bool) { return "en", name == "LANGUAGE" }},
		Open: func(string) { t.Fatal("unsupported platform must not connect") },
		LookPath: func(string) (string, error) {
			t.Fatal("unsupported platform must not start a program")
			return "", nil
		},
	}
	if err := join(t.Context(), m, false, false); err == nil || !strings.Contains(err.Error(), "Windows x86_64") {
		t.Fatal(err)
	}
	for _, language := range []string{"en", "ja"} {
		message := base.T(language, "cli.server.runner_join_unsupported")
		if !strings.Contains(message, "Windows x86_64") || !strings.Contains(message, "--token") || strings.Contains(message, "cli.server.") {
			t.Errorf("%s: %q", language, message)
		}
	}
}

func TestLinuxAcceptsEnrollmentAndReportsInaccessibleKVM(t *testing.T) {
	if systemd, err := joinPlatform(false, true, "en", func() error { return nil }); err != nil || !systemd {
		t.Fatal(systemd, err)
	}
	for _, language := range []string{"en", "ja"} {
		_, err := joinPlatform(false, true, language, func() error {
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

func TestServiceIsPerUserPersistentAndHasNoTokenArgument(t *testing.T) {
	script := serviceScript("C:/O'Brien/guildbotics.exe", 7878, "C:/RunnerHome")
	for _, required := range []string{
		"-AtLogOn", "Interactive", "Limited", "-RestartCount 999", "-MultipleInstances IgnoreNew", "-ExecutionTimeLimit",
		"-EncodedCommand", "Start-ScheduledTask", "--headless", "-StartWhenAvailable",
	} {
		if !strings.Contains(script, required) {
			t.Error(required)
		}
	}
	if strings.Contains(script, "--token") || strings.Contains(script, "GUILDBOTICS_RUNNER_TOKEN") {
		t.Error("the script carries a credential")
	}
	var encoded string
	for line := range strings.Lines(script) {
		if rest, ok := strings.CutPrefix(strings.TrimRight(line, "\r\n"), "$encoded = '"); ok {
			encoded = strings.TrimRight(rest, "'")
			break
		}
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(data)%2 != 0 {
		t.Fatal(err)
	}
	words := make([]uint16, len(data)/2)
	for i := range words {
		words[i] = binary.LittleEndian.Uint16(data[2*i:])
	}
	supervisor := string(utf16.Decode(words))
	for _, required := range []string{
		"while ($true)", "& $runner runner", "Start-Sleep -Seconds 15", "catch { }", "C:/O''Brien/guildbotics.exe",
		"GUILDBOTICS_SERVER_PORT='7878'", "GUILDBOTICS_HOME='C:/RunnerHome'",
	} {
		if !strings.Contains(supervisor, required) {
			t.Error(required)
		}
	}
	if strings.Contains(supervisor, "exit $LASTEXITCODE") {
		t.Error("the supervisor exits")
	}
	before := func(earlier, later string) {
		i, j := strings.Index(script, earlier), strings.Index(script, later)
		if i < 0 || j < 0 || i >= j {
			t.Errorf("%q is not before %q", earlier, later)
		}
	}
	before("$observed = @(Get-CimInstance", "Stop-ScheduledTask")
	before("$null = Get-RunnerProcess $process", "Stop-ScheduledTask")
	for _, required := range []string{"-MethodName GetOwnerSid", "$live.CreationDate -eq $process.CreationDate", "$handles[$key] = $target"} {
		if !strings.Contains(script, required) {
			t.Error(required)
		}
	}
	if literal("a'b") != "'a''b'" {
		t.Error(literal("a'b"))
	}
}
