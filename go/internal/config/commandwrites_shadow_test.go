package config

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base"
)

// writer is a writer under root's identity lock, released when the test
// ends.
func writer(t *testing.T, root string) *base.Writer {
	t.Helper()
	lock, err := base.AcquireIdentityLock(root, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lock.Release)
	return lock.Writer()
}

// A template in the project's language runs before the workspace's plain
// file, while the workspace's plain file runs before a plain template.
func TestACreateIsRefusedWhereATemplateWouldRunInsteadAndAllowedOverAPlainOne(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	r := CommandRoots{Config: filepath.Join(root, ".guildbotics", "config"), Templates: filepath.Join(root, "templates")}
	put(t, r.Templates, "commands/localized.ja.md", "template\n")
	put(t, r.Templates, "commands/plain.md", "template\n")
	w := writer(t, root)
	_, err := r.CreateFile(w, "localized", FormatMarkdown, nil, "ja")
	refused, ok := errors.AsType[*Refused](err)
	if !ok || refused.Status != 409 || refused.Code != "command_file_shadowed" || refused.Key != "command_file_shadowed" ||
		len(refused.Context) != 1 || refused.Context["shadow_source"] != "template" {
		t.Errorf("localized: %v", err)
	}
	if _, err := os.Stat(filepath.Join(r.Config, "commands", "localized.md")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("localized written: %v", err)
	}
	created, err := r.CreateFile(w, "plain", FormatMarkdown, nil, "ja")
	if _, missing := os.Stat(filepath.Join(r.Config, "commands", "plain.md")); err != nil || missing != nil || created["command"] != "plain" {
		t.Errorf("plain: %v %v", created, err)
	}
}

func TestShadowSourceNamesWhereTheCommandResolves(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	r := CommandRoots{Config: filepath.Join(root, "config"), Templates: filepath.Join(root, "templates")}
	for path, source := range map[string]string{
		"": "workspace",
		filepath.Join(r.Config, "commands", "review.md"):                             "workspace",
		filepath.Join(r.Templates, "commands", "review.md"):                          "template",
		filepath.Join(r.Config, "team", "members", "alice", "commands", "review.md"): "member",
	} {
		if got := r.ShadowSource(path); got != source {
			t.Errorf("%q: %s", path, got)
		}
	}
}

// A write that fails puts back the files the apply had written before it.
// The second file's name leaves no room for the temporary file it is
// written through, so its write fails whoever runs the test, root too.
func TestAFailedApplyPutsBackWhatItHadWritten(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Windows limits the path, not the name")
	}
	root := t.TempDir()
	r := CommandRoots{Config: filepath.Join(root, ".guildbotics", "config"), Templates: filepath.Join(root, "templates")}
	before := "---\nbrain: none\n---\nFirst.\n"
	first := filepath.Join(r.Config, "commands", "first.md")
	put(t, r.Config, "commands/first.md", before)
	long := "locked/" + strings.Repeat("m", 245)
	_, err := r.ApplyChanges(writer(t, root), []Change{
		{Operation: OperationUpdate, Command: "first", Format: FormatMarkdown, RelativePath: "first.md",
			Content: "---\nbrain: default\n---\nTranslate.\n", FileID: CommandFileID("first.md"),
			ExpectedRevision: CommandFileRevision([]byte(before))},
		{Operation: OperationCreate, Command: long, Format: FormatShell, RelativePath: long + ".sh", Content: "echo\n"},
	}, "en")
	if err == nil {
		t.Fatal("the second write succeeded")
	}
	if _, refused := errors.AsType[*Refused](err); refused {
		t.Fatalf("refused before writing: %v", err)
	}
	if text, _ := os.ReadFile(first); string(text) != before {
		t.Errorf("the written file is not put back: %q", text)
	}
	if _, err := os.Stat(filepath.Join(r.Config, "commands", long+".sh")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("made: %v", err)
	}
}
