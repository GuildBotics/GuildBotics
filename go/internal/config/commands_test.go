package config

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"
)

func TestFrontmatterRunsFromTheFirstLineToTheNextRule(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]string{
		"---\na: 1\n---\nbody": "a: 1\n", "---\r\na: 1\r\n---\r\n": "a: 1\r\n", "---\n---\n": "",
	} {
		if got, ok := frontmatter(text); !ok || got != want {
			t.Errorf("%q: %q %v", text, got, ok)
		}
	}
	for _, text := range []string{"--- \na: 1\n---\n", "---\na: 1\n", "body\n---\na: 1\n---\n"} {
		if got, ok := frontmatter(text); ok {
			t.Errorf("%q: %q", text, got)
		}
	}
}

func TestANameIsTriedByExtensionMemberLanguageAndRoot(t *testing.T) {
	t.Parallel()
	r := CommandRoots{Config: filepath.FromSlash("/w"), Templates: filepath.FromSlash("/t")}
	candidates := func(name, language, person string) ([]string, error) {
		got, err := r.Candidates(name, language, person)
		for i := range got {
			got[i] = filepath.ToSlash(got[i])
		}
		return got, err
	}
	got, err := candidates("x", "ja", "tamo")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"/w/team/members/tamo/commands/x.ja.md", "/t/team/members/tamo/commands/x.ja.md",
		"/w/team/members/tamo/commands/x.en.md", "/t/team/members/tamo/commands/x.en.md",
		"/w/team/members/tamo/commands/x.md", "/t/team/members/tamo/commands/x.md",
		"/w/commands/x.ja.md", "/t/commands/x.ja.md", "/w/commands/x.en.md", "/t/commands/x.en.md",
		"/w/commands/x.md", "/t/commands/x.md",
	}
	if !slices.Equal(got[:12], want) || len(got) != 60 {
		t.Errorf("x: %q", got)
	}
	if got, _ := candidates("x.py", "", ""); !slices.Equal(got, []string{"/w/commands/x.py", "/t/commands/x.py"}) {
		t.Errorf("x.py: %q", got)
	}
	if _, err := candidates("x", "ja", "../x"); err == nil || err.Error() != "'../x' is not a member's ID." {
		t.Errorf("../x: %v", err)
	}
	for _, name := range []string{"/tmp/x.md", "../x", "a/../../x", "a/../x", "./x", ""} {
		if _, err := candidates(name, "ja", "tamo"); err == nil || err.Error() != "'"+name+"' is not a command's name." {
			t.Errorf("%q: %v", name, err)
		}
	}
	// Empty names, and a "." after the first, are no names of the path.
	for name, first := range map[string]string{
		"a//b.md": "/w/commands/a/b.ja.md", "a/./b.md": "/w/commands/a/b.ja.md",
		"a.md/": "/w/commands/a.ja.md", "a/": "/w/commands/a/.md.ja",
	} {
		if got, err := candidates(name, "ja", ""); err != nil || got[0] != first {
			t.Errorf("%q: %q %v", name, got, err)
		}
	}
}

func TestMetadataFilesAreNoCommands(t *testing.T) {
	t.Parallel()
	if !isCommandFile("a/x.MD") {
		t.Error("x.MD")
	}
	for _, path := range []string{"a/x.metadata.yml", "a/x.metadata.ja.yml", "a/x.txt"} {
		if isCommandFile(path) {
			t.Error(path)
		}
	}
}

// A declaration's plain values are read as YAML 1.1 reads them, and a list
// field declared as a tuple is refused.
func TestADeclarationReadsBooleansAsYAML11Does(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for text, readOnly := range map[string]bool{"on": true, "Yes": true, "OFF": false, "true": true} {
		file := filepath.Join(dir, text+".md")
		putFile(t, file, "---\nread_only: "+text+"\n---\n")
		if got, err := (CommandRoots{Config: dir}).Access(file); err != nil || got.ReadOnly != readOnly {
			t.Errorf("%s: %+v %v", text, got, err)
		}
	}
	for name, source := range map[string]string{
		"quoted.md": "---\nread_only: 'on'\n---\n",
		"tupled.py": "COMMAND_METADATA = {\"read_only\": True, \"inspects\": (\"config\",)}\n",
	} {
		file := filepath.Join(dir, name)
		putFile(t, file, source)
		if _, err := (CommandRoots{Config: dir}).Access(file); !errors.As(err, new(*CommandProblem)) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
