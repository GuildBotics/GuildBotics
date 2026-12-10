package config

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"guildbotics/go/internal/base"
)

// refusal is err's code and context, "" when it is no refusal.
func refusal(err error) (string, map[string]any) {
	if refused, ok := errors.AsType[*Refused](err); ok {
		return refused.Code, refused.Context
	}
	return "", nil
}

// A shared command file is created only where its name runs it, changed
// only at the revision read, and reviewed changes are applied all or none.
func TestSharedCommandFilesAreWrittenOnlyAsTheyRun(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	r := CommandRoots{Config: filepath.Join(root, ".guildbotics", "config"), Templates: filepath.Join(root, "templates")}
	put(t, r.Templates, "commands/ask.ja.md", "---\nbrain: none\n---\n")
	lock, err := base.AcquireIdentityLock(root, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	w := lock.Writer()

	created, err := r.CreateFile(w, "tools/check", FormatShell, nil, "ja")
	path := filepath.Join(r.Config, "commands", "tools", "check.sh")
	if err != nil || created["relative_path"] != "tools/check.sh" || created["content"] != FormatShell.initial() {
		t.Fatalf("%v %v", created, err)
	}
	if info, err := os.Stat(path); runtime.GOOS != "windows" && (err != nil || info.Mode().Perm() != 0o755) {
		t.Errorf("mode %v %v", info, err)
	}
	_, err = r.CreateFile(w, "tools/check", FormatMarkdown, nil, "ja")
	if code, _ := refusal(err); code != "command_file_exists" {
		t.Errorf("a second format: %v", err)
	}
	// The name is read trimmed, so a padded one names the same file.
	_, err = r.CreateFile(w, " tools/check ", FormatShell, nil, "ja")
	if code, _ := refusal(err); code != "command_file_exists" {
		t.Errorf("a padded name: %v", err)
	}
	_, err = r.CreateFile(w, "ask", FormatMarkdown, nil, "ja")
	if code, context := refusal(err); code != "command_file_shadowed" || context["shadow_source"] != "template" {
		t.Errorf("shadowed: %v %v", err, context)
	}

	id := created["id"].(string)
	revision := created["revision"].(string)
	_, err = r.UpdateFile(w, id, "echo changed\n", "stale", "ja")
	if code, context := refusal(err); code != "command_file_changed" || context["current_revision"] != revision {
		t.Errorf("stale: %v", err)
	}
	if updated, err := r.UpdateFile(w, id, "echo changed\n", revision, "ja"); err != nil || updated["content"] != "echo changed\n" {
		t.Errorf("updated: %v %v", updated, err)
	}

	// The second change is invalid, so the first is not written either.
	_, err = r.ApplyChanges(w, []Change{
		{Operation: OperationCreate, Command: "first", Format: FormatYAML, RelativePath: "first.yaml", Content: "commands: []\n"},
		{Operation: OperationCreate, Command: "second", Format: FormatMarkdown, RelativePath: "second.md", Content: "Body.\n"},
	}, "ja")
	if code, context := refusal(err); code != "command_file_invalid_source" || context["reason"] != "generated_brain_not_explicit" {
		t.Errorf("an invalid change: %v", err)
	}
	if _, err := os.Stat(filepath.Join(r.Config, "commands", "first.yaml")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("first written: %v", err)
	}
	applied, err := r.ApplyChanges(w, []Change{
		{Operation: OperationCreate, Command: "first", Format: FormatYAML, RelativePath: "first.yaml", Content: "commands: []\n"},
	}, "ja")
	if err != nil || len(applied["files"].([]any)) != 1 {
		t.Errorf("applied: %v %v", applied, err)
	}
}
