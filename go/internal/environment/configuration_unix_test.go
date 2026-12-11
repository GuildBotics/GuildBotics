//go:build unix

package environment

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"guildbotics/go/internal/base"
)

func TestACopyKeepsWhatTheConfigurationHeldWhenItWasTaken(t *testing.T) {
	t.Parallel()
	workspace := t.TempDir()
	config := filepath.Join(workspace, ".guildbotics", "config")
	reports := filepath.Join(config, "commands", "reports")
	mkdirs(t, reports)
	script := filepath.Join(reports, "weekly.sh")
	if err := os.WriteFile(script, []byte("echo old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(script, 0o755); err != nil {
		t.Fatal(err)
	}
	source, err := base.NormalizePath(config, "")
	if err != nil {
		t.Fatal(err)
	}
	commands := filepath.Join(config, "commands")
	symlinkAt(t, "reports", filepath.Join(commands, "alias"))
	symlinkAt(t, filepath.Join(source, "commands", "reports"), filepath.Join(commands, "full"))
	symlinkAt(t, "/elsewhere", filepath.Join(commands, "out"))
	// As the OS hands the name out, not as the host spells it.
	symlinkAt(t, reports, filepath.Join(commands, "spelled"))
	symlinkAt(t, source, filepath.Join(config, "whole"))
	symlinkAt(t, source+"/commands/../commands/reports", filepath.Join(commands, "climbing"))

	copied, err := CopyConfiguration(deviceBeside(workspace), workspace)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, []byte("echo new\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	weekly := filepath.Join(copied.Path(), "commands", "reports", "weekly.sh")
	if text, err := os.ReadFile(weekly); err != nil || string(text) != "echo old\n" {
		t.Error(string(text), err)
	}
	if info, err := os.Stat(weekly); err != nil || info.Mode().Perm() != 0o755 {
		t.Error(info, err)
	}
	for _, link := range []string{"alias", "full", "spelled", "climbing", "../whole/commands/reports"} {
		text, err := os.ReadFile(filepath.Join(copied.Path(), "commands", link, "weekly.sh"))
		if err != nil || string(text) != "echo old\n" {
			t.Error(link, string(text), err)
		}
	}
	for link, want := range map[string]string{"commands/full": "../commands/reports", "commands/out": "/elsewhere", "whole": "."} {
		if target, err := os.Readlink(filepath.Join(copied.Path(), link)); err != nil || target != want {
			t.Error(link, target, err)
		}
	}
	if copied.Source() != source {
		t.Error(copied.Source())
	}
	original := filepath.Join(source, "commands", "reports", "weekly.sh")
	if path, ok := copied.Original(weekly); !ok || path != original {
		t.Error(path, ok)
	}
	if path, ok := copied.Original(script); ok {
		t.Error(path)
	}
	if path, ok := copied.Original(copied.Path()); !ok || path != source {
		t.Error(path, ok)
	}
	if spoken := copied.Spoken(weekly + ": not a mapping"); spoken != original+": not a mapping" {
		t.Error(spoken)
	}
	kept := copied.Path()
	if err := copied.Close(); err != nil || exists(kept) {
		t.Error("the copy does not go with its run", err)
	}
}

func TestAConfigurationReachedThroughALinkOrUnreadableIsRefusedByName(t *testing.T) {
	t.Parallel()
	workspace := t.TempDir()
	elsewhere := filepath.Join(workspace, "elsewhere")
	mkdirs(t, filepath.Join(elsewhere, "config"))
	symlinkAt(t, elsewhere, filepath.Join(workspace, ".guildbotics"))
	if copied, err := CopyConfiguration(deviceBeside(workspace), workspace); err == nil {
		t.Error("a configuration behind a link was copied", copied.Path())
	}

	workspace = t.TempDir()
	locked := filepath.Join(workspace, ".guildbotics", "config", "team", "locked.yml")
	put(t, workspace, ".guildbotics/config/team/locked.yml", "x: 1\n")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	// A process that reads it anyway (root) has nothing to refuse.
	if _, err := os.ReadFile(locked); err == nil {
		return
	}
	copied, err := CopyConfiguration(deviceBeside(workspace), workspace)
	if err == nil || !strings.Contains(err.Error(), "locked.yml") {
		t.Error(copied, err)
	}
	if entries, _ := os.ReadDir(filepath.Join(workspace, "device", "data", "run", "configurations")); len(entries) != 0 {
		t.Error("a failed copy was left behind", entries)
	}
}
