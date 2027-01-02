package hubcli

import (
	"archive/tar"
	"bytes"
	"encoding/json/v2"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/vm"
)

func TestEnvironmentImageCLIValidatesArchivesBeforePlacingTheRuntime(t *testing.T) {
	t.Parallel()
	env := cliTestEnv(t).With("LANGUAGE", "en")
	root := filepath.Join(env.Home, "machine")
	env = env.With("GUILDBOTICS_HOME", root)
	path := filepath.Join(env.Home, "not an image.tar")
	writeFixture(t, path, "invalid archive", 0o600)
	run := func(code int, args ...string) string {
		t.Helper()
		cmd := basetest.Command(t, "guildbotics", env, args...)
		out, err := cmd.CombinedOutput()
		if err == nil || cmd.ProcessState.ExitCode() != code {
			t.Fatalf("%v: %v %s", args, err, out)
		}
		return string(out)
	}
	if result := run(1, "environment", "image", "load", path, "--tag", "local/agent:1"); !strings.Contains(result, "Could not read image archive") ||
		!strings.Contains(result, "not an image.tar") || !strings.Contains(result, "failed to read entire block") {
		t.Errorf("archive error %s", result)
	}
	if result := run(1, "environment", "image", "load", "--ci", path); !strings.Contains(result, "No GuildBotics workspace is selected.") {
		t.Errorf("selection error %s", result)
	}
	workspace := filepath.Join(env.Home, "workspace")
	writeFixture(t, filepath.Join(workspace, workspaceProject), "name: Fixture\n", 0o600)
	run(2, "environment", "--workspace", workspace, "image", "load", "--ci", filepath.Join(env.Home, "missing.tar"))
	if result := run(1, "environment", "--workspace", workspace, "image", "load", "--ci", path); !strings.Contains(result, "Could not read image archive") {
		t.Errorf("local archive error %s", result)
	}
	arch := "arm64"
	if environment.DeviceArchitecture() == arch {
		arch = "amd64"
	}
	var archive bytes.Buffer
	writer := tar.NewWriter(&archive)
	for name, content := range map[string]string{
		"manifest.json": `[{"Config":"config.json","RepoTags":["local/agent:1"],"Layers":[]}]`,
		"config.json":   fmt.Sprintf(`{"architecture":%q,"os":"linux"}`, arch),
	} {
		if err := writer.WriteHeader(&tar.Header{Name: name, Size: int64(len(content)), Mode: 0o600}); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, path, archive.String(), 0o600)
	if result := run(1, "environment", "image", "load", path); !strings.Contains(result, arch) ||
		!strings.Contains(result, environment.DeviceArchitecture()) {
		t.Errorf("architecture error %s", result)
	}
	if _, err := os.Stat(filepath.Join(root, "data", "msb")); !os.IsNotExist(err) {
		t.Errorf("validation placed runtime files: %v", err)
	}
}

func TestEnvironmentImageDeclareMergesDigestsAndPreservesOtherSettings(t *testing.T) {
	t.Parallel()
	env := cliTestEnv(t).With("LANGUAGE", "en")
	workspace := filepath.Join(env.Home, "workspace")
	declaration := filepath.Join(workspace, ".guildbotics/config/intelligences/agent_environment.yml")
	writeFixture(t, declaration, "dns:\n  nameservers: [1.1.1.1, 8.8.8.8]\n", 0o600)
	// Test binaries do not have the source tree embedded in their link flags.
	run := func(code int, args ...string) string {
		t.Helper()
		cmd := basetest.Command(t, "guildbotics", env, append([]string{"environment", "--workspace", workspace, "image", "declare"}, args...)...)
		out, err := cmd.CombinedOutput()
		if (err == nil) != (code == 0) || cmd.ProcessState.ExitCode() != code {
			t.Fatalf("%v: %v %s", args, err, out)
		}
		return string(out)
	}
	amd := "sha256:" + strings.Repeat("a", 64)
	arm := "sha256:" + strings.Repeat("b", 64)
	other := "sha256:" + strings.Repeat("c", 64)
	run(0, "local/agent:1", "--digest", "amd64="+amd)
	if got := run(0, "local/agent:1", "--digest", "arm64="+arm); !strings.Contains(got, amd) || !strings.Contains(got, arm) {
		t.Fatalf("did not merge architectures: %s", got)
	}
	if got := run(0, "local/agent:2", "--digest", "amd64="+other); strings.Contains(got, arm) || !strings.Contains(got, other) {
		t.Fatalf("replaced image kept the old digest: %s", got)
	}
	run(2)
	run(2, "local/agent:1", "--default")
	run(2, "local/agent:1", "--digest", "invalid")
	run(1, "local/agent:1", "--digest", "amd64=sha256:x")
	raw, err := os.ReadFile(declaration)
	var settings map[string]any
	if err != nil || json.Unmarshal(raw, &settings) != nil || !bytes.Contains(raw, []byte("8.8.8.8")) || !bytes.Contains(raw, []byte(other)) {
		t.Fatalf("declaration %s %v", raw, err)
	}
}

func TestEnvironmentImageDeclareOfAnImageNotHeldShowsTheManagedCLIsLoadCommand(t *testing.T) {
	t.Parallel()
	env := cliTestEnv(t).With("LANGUAGE", "en")
	name := `it's a "machine"`
	if runtime.GOOS == "windows" {
		name = "it's a machine" // Windows has no quotes in names.
	}
	root := filepath.Join(env.Home, name)
	env = env.With("GUILDBOTICS_HOME", root)
	workspace := filepath.Join(env.Home, "workspace")
	writeFixture(t, filepath.Join(workspace, workspaceProject), "name: Fixture\n", 0o600)
	// The runtime holds no image, so declaring one reads the empty store
	// without running the placeholder runtime files.
	for _, path := range vm.RuntimeFiles(filepath.Join(root, "data", "msb")) {
		writeFixture(t, path, "runtime", 0o755)
	}
	cmd := basetest.Command(t, "guildbotics", env, "environment", "--workspace", workspace, "image", "declare", "local/agent:1")
	// Test binaries have no source tree, so the templates resolve from here.
	templates, err := filepath.Abs(filepath.Join("..", "..", "..", "guildbotics"))
	if err != nil {
		t.Fatal(err)
	}
	cmd.Dir = templates
	out, err := cmd.CombinedOutput()
	if err == nil || cmd.ProcessState.ExitCode() != 1 {
		t.Fatalf("declared an image the device does not hold: %v %s", err, out)
	}
	_, command, _ := strings.Cut(string(out), "`")
	command, _, _ = strings.Cut(command, "`")
	words, found := strings.CutSuffix(command, " <archive.tar>")
	if !found {
		t.Fatalf("no load command in %s", out)
	}
	split, err := exec.Command("sh", "-c", `printf '%s\n' `+words).Output()
	want := strings.Join([]string{base.ManagedCLI(root), "environment", "image", "load"}, "\n") + "\n"
	if err != nil || string(split) != want {
		t.Fatalf("load command %q splits into %q: %v", command, split, err)
	}
}

func TestEnvironmentStatusRetainsSnapshotRetryDeadline(t *testing.T) {
	t.Parallel()
	env := cliTestEnv(t).With("LANGUAGE", "en", "TZ", "UTC")
	root := filepath.Join(env.Home, "workspace")
	writeFixture(t, filepath.Join(root, workspaceProject), "name: Fixture\n", 0600)
	pkg, err := filepath.Abs("../../../guildbotics")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range vm.RuntimeFiles(filepath.Join(env.Home, ".guildbotics", "data", "msb")) {
		writeFixture(t, path, "runtime", 0755)
	}
	writeFixture(t, filepath.Join(root, ".guildbotics", "config", "intelligences", "agent_environment.yml"), "dns: {nameservers: [1.1.1.1]}\n", 0600)
	status := func(format string) string {
		cmd := basetest.Command(t, "guildbotics", env, "environment", "--workspace", root, "status", "--format", format)
		cmd.Dir = pkg
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%v stdout=%q stderr=%q", err, out, stderr.String())
		}
		return string(out)
	}
	var result struct {
		Snapshot struct {
			Name    string `json:"name"`
			RetryAt uint64 `json:"next_retry_at"`
		} `json:"snapshot"`
	}
	read := func() {
		out := status("json")
		if err := json.Unmarshal([]byte(out), &result); err != nil || result.Snapshot.Name == "" {
			t.Fatalf("%v %s", err, out)
		}
	}
	read()
	marker := filepath.Join(environment.SnapshotsDir(root), result.Snapshot.Name+".failed")
	writeFixture(t, marker, "fixture", 0600)
	at := time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(marker, at, at); err != nil {
		t.Fatal(err)
	}
	read()
	if result.Snapshot.RetryAt != uint64(at.Add(10*time.Minute).UnixMilli()) {
		t.Fatalf("%+v %s", result, status("json"))
	}
	for language, caption := range map[string]string{"en": "Next automatic build: ", "ja": "次の自動作成: "} {
		env = env.With("LANGUAGE", language)
		if out := status("markdown"); !strings.Contains(out, caption+"2026-11-17T00:10:00+00:00") {
			t.Fatal(out)
		}
	}
}
