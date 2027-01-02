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
	"slices"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/vm"
	"guildbotics/go/internal/vm/vmtest"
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

// A crash leaves the exec logs of a microVM, which an earlier release wrote
// logins into: the next command that opens the runtime removes them, and
// leaves those of other microVMs of the same runtime home.
func TestEnvironmentCommandRemovesTheExecLogsACrashedMicroVMLeft(t *testing.T) {
	t.Parallel()
	env := cliTestEnv(t).With("LANGUAGE", "en")
	root := filepath.Join(env.Home, "machine")
	env = env.With("GUILDBOTICS_HOME", root)
	workspace := filepath.Join(env.Home, "workspace")
	writeFixture(t, filepath.Join(workspace, workspaceProject), "name: Fixture\n", 0o600)
	home := filepath.Join(root, "data", "msb")
	for _, path := range vm.RuntimeFiles(home) {
		writeFixture(t, path, "runtime", 0o755)
	}
	const every = "exec.log exec.log.1 runtime.log"
	left := map[string]string{
		"guildbotics-0123456789ab": "runtime.log",
		"bv-job-att_01":            every, "guildbotics-shared-test-1": every, "guildbotics-0123456789abcd": every,
	}
	logs := func(name string) string { return filepath.Join(home, "sandboxes", name, "logs") }
	for name := range left {
		for log := range strings.FieldsSeq(every) {
			writeFixture(t, filepath.Join(logs(name), log), "synthetic", 0o600)
		}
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
	for name, want := range left {
		entries, err := os.ReadDir(logs(name))
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		if got := strings.Join(names, " "); got != want {
			t.Errorf("%s keeps %s, want %s: %s", name, got, want, out)
		}
	}
}

// environmentCLI runs `environment` on workspace of a device whose runtime
// files are placeholders, and is what it answers and its exit code.
func environmentCLI(t *testing.T, env basetest.Env, workspace string) func(args ...string) (string, int) {
	t.Helper()
	for _, path := range vm.RuntimeFiles(filepath.Join(env.Vars["GUILDBOTICS_HOME"], "data", "msb")) {
		writeFixture(t, path, "runtime", 0o755)
	}
	// Test binaries have no source tree, so the templates resolve from here.
	templates, err := filepath.Abs(filepath.Join("..", "..", "..", "guildbotics"))
	if err != nil {
		t.Fatal(err)
	}
	return func(args ...string) (string, int) {
		t.Helper()
		cmd := basetest.Command(t, "guildbotics", env, append([]string{"environment", "--workspace", workspace}, args...)...)
		var log bytes.Buffer
		cmd.Dir, cmd.Stderr = templates, &log
		out, _ := cmd.Output()
		if code := cmd.ProcessState.ExitCode(); code != 0 {
			t.Logf("%v: %d %s", args, code, log.Bytes())
		}
		return string(out), cmd.ProcessState.ExitCode()
	}
}

// The person reads from the CLI when a failed build is tried again.
func TestEnvironmentStatusTellsWhenAFailedBuildIsTriedAgain(t *testing.T) {
	t.Parallel()
	env := cliTestEnv(t).With("LANGUAGE", "ja", "TZ", "UTC")
	env = env.With("GUILDBOTICS_HOME", filepath.Join(env.Home, "machine"))
	workspace := filepath.Join(env.Home, "workspace")
	writeFixture(t, filepath.Join(workspace, ".guildbotics/config/intelligences/agent_environment.yml"), "dns: {nameservers: [1.1.1.1]}\n", 0o600)
	recipe, err := environment.LoadRecipe(filepath.Join("..", "..", "..", "guildbotics", "templates"), nil)
	if err != nil {
		t.Fatal(err)
	}
	failed := filepath.Join(environment.SnapshotsDir(workspace), recipe.Name("")+".failed")
	writeFixture(t, failed, "the download failed", 0o600)
	ended := time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(failed, ended, ended); err != nil {
		t.Fatal(err)
	}
	run := environmentCLI(t, env, workspace)
	out, code := run("status", "--format", "json")
	var status struct {
		Setting  string `json:"setting"`
		Snapshot struct {
			State   string  `json:"state"`
			Detail  string  `json:"detail"`
			RetryAt float64 `json:"next_retry_at"`
		} `json:"snapshot"`
	}
	if err := json.Unmarshal([]byte(out), &status); err != nil || code != 0 || status.Setting != "snapshot" || status.Snapshot.State != "failed" ||
		status.Snapshot.Detail != "the download failed" || status.Snapshot.RetryAt != float64(ended.Add(10*time.Minute).UnixMilli()) {
		t.Errorf("%d %v %s", code, err, out)
	}
	if out, code := run("status"); code != 0 || !strings.Contains(out, "2026-11-12T00:10:00") {
		t.Errorf("%d %s", code, out)
	}
}

// An image other than the declared one is used all the same: the person is
// warned, beside the image too, and told how to load the declared one.
func TestEnvironmentStatusWarnsOfAnImageOtherThanTheDeclaredOne(t *testing.T) {
	t.Parallel()
	env := cliTestEnv(t).With("LANGUAGE", "en")
	env = env.With("GUILDBOTICS_HOME", filepath.Join(env.Home, "machine"))
	workspace, archive := filepath.Join(env.Home, "workspace"), filepath.Join(env.Home, "image.tar")
	writeFixture(t, filepath.Join(workspace, ".guildbotics/config/intelligences/agent_environment.yml"),
		"dns: {nameservers: [1.1.1.1]}\nimage: {reference: 'local/agent:1', digests: {"+environment.DeviceArchitecture()+": 'sha256:"+strings.Repeat("a", 64)+"'}}\n", 0o600)
	if _, err := vmtest.ImageArchive(archive, "local/agent:1", "first"); err != nil {
		t.Fatal(err)
	}
	run := environmentCLI(t, env, workspace)
	if out, code := run("image", "load", archive); code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	out, code := run("status", "--format", "json")
	var status struct {
		Setting string `json:"setting"`
		Warning string `json:"warning"`
		Image   struct {
			Present bool   `json:"present"`
			Problem string `json:"problem"`
			Warning string `json:"warning"`
		} `json:"image"`
	}
	if err := json.Unmarshal([]byte(out), &status); err != nil || code != 0 || status.Setting != "snapshot" || status.Image.Present || status.Image.Problem != "" ||
		!strings.Contains(status.Warning, "environment image load") || status.Image.Warning != status.Warning {
		t.Errorf("%d %v %s", code, err, out)
	}
}

// The environments of a workspace are removed with the record of a failed
// build, not while one is built, and the logins stay.
func TestEnvironmentRemoveKeepsTheLoginsAndWaitsForNoBuild(t *testing.T) {
	t.Parallel()
	env := cliTestEnv(t).With("LANGUAGE", "en")
	env = env.With("GUILDBOTICS_HOME", filepath.Join(env.Home, "machine"))
	workspace := filepath.Join(env.Home, "workspace")
	writeFixture(t, filepath.Join(workspace, workspaceProject), "name: Fixture\n", 0o600)
	const name = "guildbotics-0123456789abcdef"
	snapshots := environment.SnapshotsDir(workspace)
	if err := vmtest.Snapshot(filepath.Join(snapshots, name), "sha256:"+strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	failed, login := filepath.Join(snapshots, name+".failed"), filepath.Join(workspace, ".guildbotics/local/agent_environment/logins/fixture")
	writeFixture(t, failed, "broken", 0o600)
	writeFixture(t, login, "synthetic login", 0o600)
	left := func() []bool {
		var there []bool
		for _, path := range []string{filepath.Join(snapshots, name), failed, login} {
			_, err := os.Stat(path)
			there = append(there, err == nil)
		}
		return there
	}
	run := environmentCLI(t, env, workspace)
	build, err := base.TryLock(filepath.Join(snapshots, vm.SnapshotBuildLock))
	if err != nil || build == nil {
		t.Fatal(err)
	}
	out, code := run("remove")
	build.Release()
	if code != 1 || !slices.Equal(left(), []bool{true, true, true}) {
		t.Errorf("under a build: %d %s, left %v", code, out, left())
	}
	if out, code := run("remove"); code != 0 || !strings.Contains(out, "removed "+name) || !slices.Equal(left(), []bool{false, false, true}) {
		t.Errorf("%d %s, left %v", code, out, left())
	}
}
