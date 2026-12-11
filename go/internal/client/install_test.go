package client

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"guildbotics/go/internal/base"
)

func TestRetryFinishesAnInterruptedManagedSkillInstall(t *testing.T) {
	directory := t.TempDir()
	skill, sidecar := filepath.Join(directory, "SKILL.md"), filepath.Join(directory, skillMetadata)
	if err := os.Mkdir(sidecar, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := installSkill(directory, []byte("new")); err == nil {
		t.Fatal("the skill was written without its metadata")
	}
	if _, err := os.Lstat(skill); err == nil {
		t.Fatal("the skill was written")
	}
	if err := os.Remove(sidecar); err != nil {
		t.Fatal(err)
	}
	for _, existing := range []string{"old", "new"} {
		if err := os.WriteFile(skill, []byte(existing), 0o600); err != nil {
			t.Fatal(err)
		}
		pending, _ := json.Marshal(map[string]string{
			"content_hash": contentHash([]byte("old")), "pending_content_hash": contentHash([]byte("new")),
		})
		if err := os.WriteFile(sidecar, pending, 0o600); err != nil {
			t.Fatal(err)
		}
		if installed, err := installSkill(directory, []byte("new")); !installed || err != nil {
			t.Fatal(installed, err)
		}
		var finished map[string]any
		data, _ := os.ReadFile(sidecar)
		if err := json.Unmarshal(data, &finished); err != nil {
			t.Fatal(err)
		}
		if _, left := finished["pending_content_hash"]; finished["content_hash"] != contentHash([]byte("new")) || left {
			t.Fatal(finished)
		}
	}
	if data, _ := os.ReadFile(skill); string(data) != "new" {
		t.Fatal(string(data))
	}
}

func TestEveryToolInTheProvisionCatalogNamesItsUserSkillsDirectory(t *testing.T) {
	var tools []map[string]any
	if err := json.Unmarshal(asset("guildbotics/templates/environment/cli_provision.json"), &tools); err != nil {
		t.Fatal(err)
	}
	if len(tools) == 0 {
		t.Fatal("no tools")
	}
	for _, tool := range tools {
		provision, _ := tool["provision"].(map[string]any)
		if skills, _ := provision["user_skills"].(string); skills == "" {
			t.Errorf("%v does not declare a user skills directory", tool["name"])
		}
	}
}

func TestTheContentHashIsFNV1a64(t *testing.T) {
	if got := contentHash(nil); got != "cbf29ce484222325" {
		t.Fatal(got)
	}
	if got := contentHash([]byte("a")); got != "af63dc4c8601ec8c" {
		t.Fatal(got)
	}
}

func TestWindowsPathPreservesEntriesAndIsIdempotent(t *testing.T) {
	const bin = `C:\Users\Person\.guildbotics\bin`
	for _, c := range []struct {
		current, want string
		changed       bool
	}{
		{"", bin, true},
		{`%SystemRoot%\bin;D:\Tools;`, `%SystemRoot%\bin;D:\Tools;` + bin, true},
		{`D:\Tools;C:/USERS/Person/.guildbotics/bin/`, "", false},
		{`"` + bin + `"`, "", false},
	} {
		if got, changed := userPath(c.current, bin); got != c.want || changed != c.changed {
			t.Errorf("%q: %q %v", c.current, got, changed)
		}
	}
}

func TestFirstExecutableOnPathIsReportedOnlyWhenItShadowsManaged(t *testing.T) {
	temp := t.TempDir()
	executable := "guildbotics"
	if runtime.GOOS == "windows" {
		executable += ".exe"
	}
	old, bin := filepath.Join(temp, "old"), filepath.Join(temp, "bin")
	for _, path := range []string{old, bin} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, executable), []byte("fixture"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	managed, err := base.Canonicalize(filepath.Join(bin, executable))
	if err != nil {
		t.Fatal(err)
	}
	separator := string(os.PathListSeparator)
	// PATHEXT may spell the same Windows file with an uppercase extension.
	for _, pathext := range []string{".COM;.EXE;.BAT;.CMD", ".com;.exe;.bat;.cmd"} {
		shadow := shadowing(old+separator+bin, managed, pathext)
		if !strings.EqualFold(shadow, filepath.Join(old, executable)) {
			t.Fatal(shadow)
		}
		if shadow := shadowing(bin+separator+old, managed, pathext); shadow != "" {
			t.Fatal(shadow)
		}
	}
}
