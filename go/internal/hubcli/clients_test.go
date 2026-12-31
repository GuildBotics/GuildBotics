package hubcli

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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
	if path := os.Getenv("GB_TEST_BLOCK_BUILD"); path != "" {
		cmd := exec.Command(os.Args[0])
		cmd.Env = append(os.Environ(), "GB_TEST_ROLE=blocked-build")
		return cmd.Run()
	}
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
	// An update that failed after building Windows, which is off by its retry.
	if out, err := run("--previous", previous); err != nil || out != "" {
		t.Fatalf("retry: %q %v", out, err)
	}
	published("linux")
}

// Neither a failed download nor another file's digest reaches the build.
func TestClientBuildStopsWithoutThePinnedCompiler(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a microVM runs the script there")
	}
	t.Parallel()
	script, err := os.ReadFile("../../../scripts/build-client.sh")
	if err != nil {
		t.Fatal(err)
	}
	for name, download := range map[string]string{
		"download": "exit 22",
		"digest":   `cd "$ROOT" && mkdir ziglang && echo fake > ziglang/zig && python3 -m zipfile -c "$5" ziglang`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			for path, content := range map[string]string{
				"scripts/build-client.sh": string(script),
				"scripts/go-build.sh":     "#!/bin/sh\ntouch \"$ROOT/built\"\n",
				"bin/uname":               "#!/bin/sh\n[ \"$1\" = -s ] && echo Linux || echo x86_64\n",
				"bin/curl":                "#!/bin/sh\ntouch \"$ROOT/asked\"\n" + download + "\n",
			} {
				// Written by a child: a process another test forks could hold a
				// descriptor of this one, and running the file would fail.
				write := exec.Command("sh", "-c", `mkdir -p "$(dirname "$0")" && cat > "$0" && chmod 700 "$0"`, filepath.Join(root, path))
				write.Stdin = strings.NewReader(content)
				if out, err := write.CombinedOutput(); err != nil {
					t.Fatalf("%v: %s", err, out)
				}
			}
			cmd := exec.CommandContext(t.Context(), filepath.Join(root, "scripts", "build-client.sh"), "macos", filepath.Join(root, "client"))
			cmd.Env = []string{"ROOT=" + root, "HOME=" + root, "ZIG_HOME=" + filepath.Join(root, "zig"),
				"PATH=" + filepath.Join(root, "bin") + string(filepath.ListSeparator) + os.Getenv("PATH")}
			out, err := cmd.CombinedOutput()
			if _, asked := os.Stat(filepath.Join(root, "asked")); err == nil || asked != nil {
				t.Fatalf("exit %v, download %v: %s", err, asked, out)
			}
			unpacked, _ := filepath.Glob(filepath.Join(root, "zig", "*", "ziglang"))
			if _, err := os.Stat(filepath.Join(root, "built")); err == nil || len(unpacked) != 0 {
				t.Fatalf("went on to the build: %v %s", unpacked, out)
			}
		})
	}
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
