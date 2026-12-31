package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// userPath reads the user's Path, or writes value as it.
func userPath(t *testing.T, value *string) string {
	t.Helper()
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
		"[Console]::OutputEncoding = [Text.UTF8Encoding]::new($false); [Console]::Write([Microsoft.Win32.Registry]::CurrentUser.CreateSubKey('Environment').GetValue('Path', '', [Microsoft.Win32.RegistryValueOptions]::DoNotExpandEnvironmentNames))")
	if value != nil {
		cmd = exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
			"$key = [Microsoft.Win32.Registry]::CurrentUser.CreateSubKey('Environment'); $kind = if ($key.GetValueNames() -contains 'Path') { $key.GetValueKind('Path') } else { [Microsoft.Win32.RegistryValueKind]::ExpandString }; $key.SetValue('Path', $env:GB_TEST_PATH, $kind)")
		cmd.Env = append(os.Environ(), "GB_TEST_PATH="+*value)
	}
	output, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(output)
}

// Only CI changes the user's Path, which the test restores.
func TestWindowsInstallUsesUserprofileAndUpdatesUserPathOnce(t *testing.T) {
	if os.Getenv("CI") == "" {
		t.Skip("changes the user's Path; runs on CI")
	}
	original := userPath(t, nil)
	t.Cleanup(func() { userPath(t, &original) })
	temp := t.TempDir()
	home := filepath.Join(temp, "利用者 space")
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	exe := built(t, temp)
	bin := filepath.Join(home, ".guildbotics", "bin")
	identity := filepath.Join(home, ".guildbotics", "identity")
	if err := os.MkdirAll(identity, 0o700); err != nil {
		t.Fatal(err)
	}
	install := func() {
		cmd := exec.Command(exe, "install")
		cmd.Env = environment([]string{"XDG_CONFIG_HOME", "GUILDBOTICS_HOME", "CLAUDE_CONFIG_DIR", "GROK_HOME", "GUILDBOTICS_IDENTITY_ROOT"},
			"USERPROFILE="+home, "GIT_CONFIG_GLOBAL="+filepath.Join(home, ".gitconfig"),
			"HOME="+filepath.Join(temp, "wrong-home"), "CODEX_HOME="+filepath.Join(home, ".codex"))
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v\n%s", err, output)
		}
		if bytes.Contains(output, []byte(`\\?\`)) || !bytes.Contains(output, []byte(filepath.Join(bin, "guildbotics.exe"))) ||
			!bytes.Contains(output, []byte(identity)) {
			t.Fatalf("install paths: %s", output)
		}
	}
	install()
	expected := bin
	if original != "" {
		expected = strings.TrimRight(original, ";") + ";" + bin
	}
	if got := userPath(t, nil); got != expected {
		t.Fatalf("%q, want %q", got, expected)
	}
	install()
	if got := userPath(t, nil); got != expected {
		t.Fatalf("%q, want %q", got, expected)
	}
	if info, err := os.Stat(filepath.Join(bin, "guildbotics.exe")); err != nil || !info.Mode().IsRegular() {
		t.Fatal(info, err)
	}
	installed, err := os.ReadFile(filepath.Join(home, ".agents", "skills", "guildbotics", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	skill, err := os.ReadFile("../../../skills/guildbotics/SKILL.md")
	if err != nil || !bytes.Equal(installed, skill) {
		t.Fatal("the installed skill differs from the repository's", err)
	}
}
