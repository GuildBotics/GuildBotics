package main

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"fmt"
	"hash/fnv"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// built is the client build, made once into dir from this checkout.
func built(t *testing.T, dir string) string {
	t.Helper()
	exe := filepath.Join(dir, "client")
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	build := exec.Command("go", "build", "-o", exe, ".")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	return exe
}

// environment is the test's environment without names, with values.
func environment(without []string, values ...string) []string {
	env := slices.DeleteFunc(os.Environ(), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return slices.ContainsFunc(append(slices.Clone(without), values...), func(drop string) bool {
			drop, _, _ = strings.Cut(drop, "=")
			return strings.EqualFold(name, drop)
		})
	})
	return append(env, values...)
}

// A distributed executable must work without looking up the build checkout.
func TestRelocatedClientInstallsEmbeddedSkillsAndHasOnlyClientCommands(t *testing.T) {
	temp := t.TempDir()
	home := filepath.Join(temp, "home")
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	exe := built(t, temp)
	run := func(args ...string) (string, string, error) {
		cmd := exec.Command(exe, args...)
		cmd.Dir = temp
		cmd.Env = environment([]string{"XDG_CONFIG_HOME", "GUILDBOTICS_HOME", "CLAUDE_CONFIG_DIR", "GROK_HOME", "GUILDBOTICS_IDENTITY_ROOT"},
			"HOME="+home, "USERPROFILE="+home, "GIT_CONFIG_GLOBAL="+filepath.Join(home, ".gitconfig"), "CODEX_HOME="+filepath.Join(home, ".codex"), "LANGUAGE=en")
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		return stdout.String(), stderr.String(), err
	}
	help, _, err := run("--help")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"member", "run", "git-credential", "open", "diagnostics", "install", "version", "licenses", "environment"} {
		if !strings.Contains(help, name) {
			t.Errorf("%s is missing from\n%s", name, help)
		}
	}
	for _, name := range []string{"connect", "machine", "server", "service", "secrets", "workspace", "branvil"} {
		if _, _, err := run(name, "--help"); err == nil {
			t.Errorf("the client has %s", name)
		}
	}
	// Of the environment, a client has only the login of its own machine. A
	// join offers it at its end, which waits for nobody without a terminal.
	if _, stderr, err := run("environment", "build"); err == nil || !strings.Contains(stderr, "build") {
		t.Errorf("the client builds an environment: %s", stderr)
	}
	if stdout, stderr, err := run("environment", "login", "claude", "--local", "--offer"); err != nil || stdout+stderr != "" {
		t.Errorf("the offer: %v %s%s", err, stdout, stderr)
	}
	for args, said := range map[string]string{
		"claude":                         "environment login claude --local",
		"codex --local":                  "Only Claude Code signs in directly",
		"claude --local --action status": "Run join with the runner role first",
	} {
		if _, stderr, err := run(append([]string{"environment", "login"}, strings.Fields(args)...)...); err == nil || !strings.Contains(stderr, said) {
			t.Errorf("login %s: %v %s", args, err, stderr)
		}
	}
	if _, _, err := run("version"); err != nil {
		t.Fatal(err)
	}
	if notices, stderr, err := run("licenses"); err != nil || !strings.Contains(notices, "\ngithub.com/superradcompany/microsandbox/sdk/go v") {
		t.Fatalf("the notices are not shown: %v\n%s", err, stderr)
	}
	if runtime.GOOS == "windows" {
		return
	}
	workspace, err := filepath.EvalSymlinks(temp)
	if err != nil {
		t.Fatal(err)
	}
	copy := filepath.Join(workspace, "work", ".guildbotics")
	data := filepath.Join(home, ".guildbotics", "data")
	for _, path := range []string{copy, data} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	registered, err := json.Marshal([]string{filepath.Dir(copy)})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "workspaces.json"), registered, 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := run("install")
	if err != nil {
		t.Fatal(err, stderr)
	}
	if !strings.Contains(stdout, copy) || !strings.Contains(stdout, "DELETE") {
		t.Fatalf("client install did not list the copy and prompt for confirmation:\n%s", stdout)
	}
	if info, err := os.Stat(copy); err != nil || !info.IsDir() {
		t.Fatalf("client install removed the copy at EOF: %v", err)
	}
	directory := filepath.Join(home, ".agents", "skills", "guildbotics")
	path := filepath.Join(directory, "SKILL.md")
	installed, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	skill, err := os.ReadFile("../../../skills/guildbotics/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(installed, skill) {
		t.Fatal("the installed skill differs from the repository's")
	}

	t.Run("retry interrupted skill install", func(t *testing.T) {
		sidecar := filepath.Join(directory, ".guildbotics-managed.json")
		if err := errors.Join(os.Remove(path), os.Remove(sidecar), os.Mkdir(sidecar, 0o700)); err != nil {
			t.Fatal(err)
		}
		if _, _, err := run("install"); err == nil {
			t.Fatal("install succeeded without writable metadata")
		}
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("skill written without metadata: %v", err)
		}
		if err := os.Remove(sidecar); err != nil {
			t.Fatal(err)
		}
		// Either write may have been the last.
		for _, current := range [][]byte{[]byte("a"), skill} {
			if err := os.WriteFile(path, current, 0o600); err != nil {
				t.Fatal(err)
			}
			check := pendingSkill(t, directory, skill)
			if retry, stderr, err := run("install"); err != nil || retry != stdout {
				t.Fatalf("retry should report the same installation: %v %s%s", err, retry, stderr)
			}
			if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, skill) {
				t.Fatalf("skill not restored: %v", err)
			}
			check()
		}
	})
	t.Run("first executable on PATH", func(t *testing.T) {
		old := filepath.Join(workspace, "guildbotics")
		if err := os.WriteFile(old, []byte("old"), 0o755); err != nil {
			t.Fatal(err)
		}
		bin := filepath.Join(workspace, "home", ".guildbotics", "bin")
		path := os.Getenv("PATH")
		for order, warn := range map[string]bool{workspace + ":" + bin: true, bin + ":" + workspace: false} {
			t.Setenv("PATH", order+":"+path)
			stdout, stderr, err := run("install")
			if err != nil || strings.Contains(stdout, old) != warn || strings.Count(stdout, filepath.Join(bin, "guildbotics")) != 1 {
				t.Fatalf("PATH %s: %v %s%s", order, err, stdout, stderr)
			}
		}
	})
}

// pendingSkill records an interrupted update from "a" to skill and returns
// the check for its completion on the next install.
func pendingSkill(t *testing.T, directory string, skill []byte) func() {
	t.Helper()
	sidecar := filepath.Join(directory, ".guildbotics-managed.json")
	hash := fnv.New64a()
	hash.Write(skill)
	want := fmt.Sprintf("%016x", hash.Sum64())
	pending := []byte(`{"content_hash":"af63dc4c8601ec8c","pending_content_hash":"` + want + `"}`)
	if err := os.WriteFile(sidecar, pending, 0o600); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		var metadata map[string]any
		data, err := os.ReadFile(sidecar)
		if err != nil || json.Unmarshal(data, &metadata) != nil {
			t.Fatalf("invalid skill metadata: %q %v", data, err)
		}
		if _, left := metadata["pending_content_hash"]; left || metadata["content_hash"] != want {
			t.Fatal(metadata)
		}
	}
}
