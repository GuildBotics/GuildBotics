package hubcli

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/ops/clientrelease"
)

// fixtureClientBuild stands in for the microVM that builds a client.
func fixtureClientBuild(_ context.Context, _, system, out, _ string, output io.Writer) error {
	if system == "macos" {
		_, _ = io.WriteString(output, "ld: missing header\n")
		return errors.New("exit 1")
	}
	return os.WriteFile(filepath.Join(out, system), []byte("built "+system), 0o700)
}

func TestHubBuildsOnlyTheClientsOtherMachinesUse(t *testing.T) {
	t.Parallel()
	env := cliTestEnv(t)
	home := filepath.Join(env.Home, "machine")
	data := filepath.Join(home, "data")
	previous := strings.Repeat("a", 40)
	before, err := clientrelease.Version(previous)
	if err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		cmd := basetest.Command(t, "client-build", env.With("GUILDBOTICS_HOME", home, "LANGUAGE", "en"),
			slices.Concat([]string{"server", "hub-clients"}, args)...)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	published := func(want ...string) {
		t.Helper()
		for _, target := range protocol.ClientTargets {
			binary, _ := clientrelease.Load(data, base.BuildVersion(), target)
			expected := ""
			if slices.Contains(want, target.System) {
				expected = "built " + target.System
			}
			if string(binary) != expected {
				t.Errorf("%s: %q, want %q", target.System, binary, expected)
			}
		}
	}
	// A Hub no other machine has joined builds nothing.
	if out, err := run("--previous", previous); err != nil || out != "" {
		t.Fatalf("no clients: %q %v", out, err)
	}
	published()
	if out, err := run("--system", "windows"); err != nil {
		t.Fatalf("windows: %s %v", out, err)
	}
	published("windows")
	if err := clientrelease.Publish(data, before, protocol.ClientTargets[1], []byte("old linux")); err != nil {
		t.Fatal(err)
	}
	if out, err := run("--previous", previous, "--system", "windows"); err != nil || strings.Contains(out, "windows") {
		t.Fatalf("built a published client again, or failed: %s %v", out, err)
	}
	published("windows", "linux")
	if out, err := run("--system", "macos"); err == nil || !strings.Contains(out, "Could not build the macos client: exit 1\nld: missing header") {
		t.Fatalf("macos: %s %v", out, err)
	}
	published("windows", "linux")
}

// The server builds in a process of its own, whose failure it shows.
func TestServerBuildsAClientInAnotherProcess(t *testing.T) {
	home := t.TempDir()
	for name, value := range map[string]string{"GB_TEST_ROLE": "client-build", "GUILDBOTICS_HOME": home, "LANGUAGE": "en"} {
		t.Setenv(name, value)
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := runHubClients(t.Context(), program, "windows"); err != nil || !clientrelease.Published(filepath.Join(home, "data"), base.BuildVersion(), protocol.ClientTargets[0]) {
		t.Fatalf("windows: %v", err)
	}
	if err := runHubClients(t.Context(), program, "macos"); err == nil || err.Error() != "Could not build the macos client: exit 1\nld: missing header" {
		t.Fatalf("macos: %v", err)
	}
}
