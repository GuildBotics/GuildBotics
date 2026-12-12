//go:build unix

package main

import (
	"bytes"
	"encoding/json/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/basetest"
)

func TestProductBinaryWaitsForTheSourceTreeBeforeRunning(t *testing.T) {
	env := basetest.NewEnv(t)
	mark := filepath.Join(env.Home, "go.mod")
	lock, err := base.TryLock(mark)
	if err != nil || lock == nil {
		t.Fatalf("reserve the build source: %v", err)
	}
	locked := true
	defer func() {
		if locked {
			lock.Release()
		}
	}()
	binary := filepath.Join(env.Home, "guildbotics")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", binary,
		"-ldflags=-X 'guildbotics/go/internal/base.sourceRoot="+env.Home+"'", ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	cmd := exec.CommandContext(t.Context(), binary, "version")
	cmd.Dir, cmd.Env = env.Home, env.List()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill() }()
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	select {
	case err := <-exited:
		t.Fatalf("version ran before the build lock was released: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	lock.Release()
	locked = false
	select {
	case err := <-exited:
		if err != nil {
			t.Fatalf("version after releasing the build lock: %v", err)
		}
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill()
		<-exited
		t.Fatal("version stayed blocked after releasing the build lock")
	}
}

func TestProductBinaryFindsItsBuildAndInstallsTheManagedEntries(t *testing.T) {
	env := basetest.NewEnv(t)
	home, err := base.Canonicalize(env.Home)
	if err != nil {
		t.Fatal(err)
	}
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(home, "guildbotics")
	build := exec.CommandContext(t.Context(), "bash", filepath.Join(root, "scripts", "go-build.sh"), "-o", binary, "./go/cmd/guildbotics")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	gitConfig := filepath.Join(home, ".gitconfig")
	env = env.With("HOME", home, "LANGUAGE", "en", "GIT_CONFIG_GLOBAL", gitConfig, "GIT_CONFIG_NOSYSTEM", "1")
	run := func(program string, environment basetest.Env, args ...string) []byte {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), program, args...)
		cmd.Dir, cmd.Env = home, environment.List()
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v %s", args, err, out)
		}
		return out
	}
	if got := strings.TrimSpace(string(run(binary, env, "server", "hub-probe", "--source"))); got != root {
		t.Fatalf("source root %q, want %q", got, root)
	}
	if got := string(run(binary, env, "server", "hub-probe", "--exit-timeout")); got != "90\n" {
		t.Errorf("stop timeout %q", got)
	}
	var declared, printed map[string]any
	raw, err := os.ReadFile(filepath.Join(root, "hub-update.json"))
	output := run(binary, env, "server", "hub-migration")
	if err != nil || json.Unmarshal(raw, &declared) != nil || json.Unmarshal(output, &printed) != nil ||
		printed["manual_update_version"] != declared["manual_update_version"] || printed["instructions"] != declared["instructions"] {
		t.Fatalf("embedded declaration %q does not match %q: %v", output, raw, err)
	}

	machine := filepath.Join(home, "extra disk", "machine")
	codex := filepath.Join(home, ".codex")
	edited := filepath.Join(codex, "skills", "guildbotics", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(edited), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(edited, []byte("user edit\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fixed := filepath.Join(home, ".guildbotics", "bin", "guildbotics")
	onPath := filepath.Join(home, ".local", "bin", "guildbotics")
	managed := filepath.Join(machine, "bin", "guildbotics")
	for range 2 {
		run(binary, env.With("GUILDBOTICS_HOME", machine), "install")
	}
	for path, target := range map[string]string{fixed: managed, onPath: fixed} {
		if got, err := os.Readlink(path); err != nil || got != target {
			t.Fatalf("%s = %q, want %q: %v", path, got, target, err)
		}
	}
	for _, entry := range []string{fixed, onPath, managed} {
		out := run(entry, env, "workspace", "status", "--format", "json")
		var status struct {
			StateFile string `json:"state_file"`
		}
		if err := json.Unmarshal(out, &status); err != nil || status.StateFile != filepath.Join(machine, "data", "active-workspace.json") {
			t.Fatalf("managed entry %s did not infer the machine root: %s %v", entry, out, err)
		}
	}
	if raw, err := os.ReadFile(edited); err != nil || !bytes.Equal(raw, []byte("user edit\n")) {
		t.Errorf("customized skill %q: %v", raw, err)
	}
	helper := run("git", env, "config", "--global", "--get-all", "credential.http://127.0.0.1:7878.helper")
	want := []string{"", "!" + base.ManagedCLICommand(managed, "git-credential")}
	if lines := strings.Split(strings.TrimSuffix(string(helper), "\n"), "\n"); !slices.Equal(lines, want) {
		t.Fatalf("helper %q, want %q", lines, want)
	}
}
