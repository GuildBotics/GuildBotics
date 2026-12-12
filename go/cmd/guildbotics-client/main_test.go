package main

import (
	"bytes"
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
			"HOME="+home, "GIT_CONFIG_GLOBAL="+filepath.Join(home, ".gitconfig"), "CODEX_HOME="+filepath.Join(home, ".codex"), "LANGUAGE=en")
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		return stdout.String(), stderr.String(), err
	}
	help, _, err := run("--help")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"member", "run", "git-credential", "connect", "open", "install", "version"} {
		if !strings.Contains(help, name) {
			t.Errorf("%s is missing from\n%s", name, help)
		}
	}
	for _, name := range []string{"server", "service", "environment", "secrets", "workspace", "diagnostics", "branvil"} {
		if _, _, err := run(name, "--help"); err == nil {
			t.Errorf("the client has %s", name)
		}
	}
	if _, _, err := run("version"); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		return
	}
	if _, stderr, err := run("install"); err != nil {
		t.Fatal(err, stderr)
	}
	installed, err := os.ReadFile(filepath.Join(home, ".agents", "skills", "guildbotics", "SKILL.md"))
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
}
