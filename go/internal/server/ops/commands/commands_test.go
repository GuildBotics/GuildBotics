package commands

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/wire"
)

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestWorkingDirectoriesExpandHomeAndAdmitOnlyAbsolutePaths(t *testing.T) {
	t.Parallel()
	home, err := base.NormalizePath(filepath.Join(t.TempDir(), "home"), "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, "work"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, cwd := range []string{"~/work", filepath.Join(home, "work")} {
		if got, refusal := workingDirectory(cwd, home, "en"); refusal != nil || got != filepath.Join(home, "work") {
			t.Errorf("%s: %s %+v", cwd, got, refusal)
		}
	}
	if _, refusal := workingDirectory("relative", home, "en"); refusal == nil || refusal.Code != "command_cwd_not_absolute" {
		t.Errorf("relative: %+v", refusal)
	}
	if got, refusal := workingDirectory("~/missing", home, "en"); refusal != nil || got != filepath.Join(home, "missing") {
		t.Errorf("missing: %s %+v", got, refusal)
	}
}

func TestRunMemberSelectionPreservesTheExplicitConfiguredAndImplicitOrder(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	config, identity := filepath.Join(dir, "config"), filepath.Join(dir, "identity")
	for _, m := range []struct{ id, name, active, kind string }{
		{"mika", "Mika", "true", "agent"},
		{"haru", "Haru", "true", "agent"},
		{"emi", "Emi", "false", "agent"},
		{"ken", "Ken", "true", "human"},
	} {
		write(t, filepath.Join(config, "team", "members", m.id, "member.yml"), "is_active: "+m.active+"\n")
		write(t, filepath.Join(identity, ".guildbotics", "config", "team", "members", m.id, "identity.yml"),
			"person_id: "+m.id+"\nname: "+m.name+"\nperson_type: "+m.kind+"\n")
	}
	load := func(configured string) team {
		write(t, filepath.Join(config, "team", "project.yml"), "name: Test\ndefault_person_id: '"+configured+"'\n")
		loaded, err := loadTeam(config, identity)
		if err != nil {
			t.Fatal(err)
		}
		return loaded
	}
	selected := func(tm team, named *string) string {
		t.Helper()
		m, refusal := tm.person(named)
		if refusal != nil {
			t.Fatalf("%v: %+v", named, refusal)
		}
		return m.PersonID
	}
	name := func(s string) *string { return &s }
	tm := load("")
	if selected(tm, name("Emi")) != "emi" || selected(tm, nil) != "haru" {
		t.Error("the named, then the first active agent")
	}
	without := func(tm team, id string) team {
		var kept []member
		for _, m := range tm.Members {
			if m.PersonID != id {
				kept = append(kept, m)
			}
		}
		tm.Members = kept
		return tm
	}
	tm = without(tm, "haru")
	if selected(tm, nil) != "mika" {
		t.Error("the next active agent")
	}
	if _, refusal := without(tm, "mika").person(nil); refusal == nil || refusal.Code != "person_selection_required" {
		t.Errorf("no active agent: %+v", refusal)
	}
	tm = load("mika")
	if selected(tm, nil) != "mika" || selected(tm, name("haru")) != "haru" {
		t.Error("the configured default, unless one is named")
	}
	if _, refusal := tm.person(name("unknown")); refusal == nil || refusal.Code != "person_not_found" {
		t.Errorf("unknown: %+v", refusal)
	}
	if _, refusal := load("removed").person(nil); refusal == nil || refusal.Code != "person_not_found" {
		t.Errorf("removed default: %+v", refusal)
	}
	// Names match in lowercase as Rust's to_lowercase has it: a final sigma
	// is ς.
	write(t, filepath.Join(identity, ".guildbotics", "config", "team", "members", "mika", "identity.yml"),
		"person_id: mika\nname: ΜΙΚΑΣ\nperson_type: agent\n")
	tm = load("")
	if selected(tm, name("μικας")) != "mika" {
		t.Error("a final sigma")
	}
	if _, refusal := tm.person(name("μικασ")); refusal == nil || refusal.Code != "person_not_found" {
		t.Errorf("a sigma that is not final: %+v", refusal)
	}
}

func TestANameIsTriedByExtensionMemberLanguageAndRoot(t *testing.T) {
	t.Parallel()
	r := roots{config: "/w", templates: "/t"}
	got, err := r.candidates("x", "ja", "aiko")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"/w/team/members/aiko/commands/x.ja.md", "/t/team/members/aiko/commands/x.ja.md",
		"/w/team/members/aiko/commands/x.en.md", "/t/team/members/aiko/commands/x.en.md",
		"/w/team/members/aiko/commands/x.md", "/t/team/members/aiko/commands/x.md",
		"/w/commands/x.ja.md", "/t/commands/x.ja.md", "/w/commands/x.en.md", "/t/commands/x.en.md",
		"/w/commands/x.md", "/t/commands/x.md",
	}
	if !slices.Equal(got[:12], want) || len(got) != 60 {
		t.Errorf("x: %q", got)
	}
	if got, _ := r.candidates("x.py", "", ""); !slices.Equal(got, []string{"/w/commands/x.py", "/t/commands/x.py"}) {
		t.Errorf("x.py: %q", got)
	}
	if _, err := r.candidates("x", "ja", "../x"); err == nil {
		t.Error("../x is no member")
	}
	for _, name := range []string{"/tmp/x.md", "../x", "a/../../x", "a/../x", "./x", ""} {
		if _, err := r.candidates(name, "ja", "aiko"); err == nil {
			t.Errorf("%q is not a command's name", name)
		}
	}
	// Empty names, and a "." after the first, are no names of the path.
	for name, first := range map[string]string{
		"a//b.md": "/w/commands/a/b.ja.md", "a/./b.md": "/w/commands/a/b.ja.md",
		"a.md/": "/w/commands/a.ja.md", "a/": "/w/commands/a/.md.ja",
	} {
		if got, err := r.candidates(name, "ja", ""); err != nil || got[0] != first {
			t.Errorf("%q: %q %v", name, got, err)
		}
	}
}

func TestADeclarationReadsBooleansAsYAML11Does(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for text, readOnly := range map[string]bool{"on": true, "Yes": true, "OFF": false, "true": true} {
		file := filepath.Join(dir, text+".md")
		write(t, file, "---\nread_only: "+text+"\n---\n")
		if got, err := access(file); err != nil || got.ReadOnly != readOnly {
			t.Errorf("%s: %+v %v", text, got, err)
		}
	}
	// Quoted, it is text.
	file := filepath.Join(dir, "quoted.md")
	write(t, file, "---\nread_only: 'on'\n---\n")
	if _, err := access(file); err == nil {
		t.Error("quoted: read as a boolean")
	}
}

func TestAFailureInTheEnvironmentIsNamedAndAnsweredAsTheHostRebuildsIt(t *testing.T) {
	t.Parallel()
	tool := func(category string) *wire.CommandReplyJsonFailureCliAgentResult {
		var result wire.CommandReplyJsonFailureCliAgentResult
		text := `{"returncode":1,"stdout":"","stderr":"","error_category":"` + category + `"}`
		if category == "" {
			text = `{"stdout":""}`
		}
		if err := json.Unmarshal([]byte(text), &result); err != nil {
			t.Fatal(err)
		}
		return &result
	}
	for _, c := range []struct {
		failure         wire.CommandReplyJsonFailure
		errorType, code string
		told            bool
	}{
		// A command's own failure, whatever its type, is a CommandError.
		{wire.CommandReplyJsonFailure{Command: true, Type: "PersonNotFoundError"}, "CommandError", "", true},
		// An AI CLI tool's, reported in full, is the tool's; its refused
		// login is what the credential alert reads.
		{wire.CommandReplyJsonFailure{Type: "CliAgentExecutionError", CliAgentResult: tool("authentication")}, "CliAgentExecutionError", "cli_agent_authentication", true},
		{wire.CommandReplyJsonFailure{Type: "CliAgentExecutionError", CliAgentResult: tool("rate_limit")}, "CliAgentExecutionError", "", true},
		// A command's own failure from a tool's still names the login.
		{wire.CommandReplyJsonFailure{Command: true, Type: "CommandError", CliAgentResult: tool("authentication")}, "CommandError", "cli_agent_authentication", true},
		// A tool's failure not reported in full is any other error.
		{wire.CommandReplyJsonFailure{Type: "CliAgentExecutionError", CliAgentResult: tool("")}, "CliAgentExecutionError", "", false},
		{wire.CommandReplyJsonFailure{Type: "ValueError"}, "ValueError", "", false},
	} {
		c.failure.Message = "boom"
		failed, told := failedInEnvironment(c.failure)
		// Only a failure the caller is told carries its message.
		if failed.ErrorType != c.errorType || failed.Code != c.code || told != c.told || (failed.Message != nil) != c.told {
			t.Errorf("%+v: %+v %v", c.failure, failed, told)
		}
	}
}

// A Python command's declaration is read only when it is read for
// certain; anything else refuses the command rather than read it as
// declaring nothing.
func TestAPythonDeclarationIsReadOnlyWhenCertain(t *testing.T) {
	t.Parallel()
	for source, want := range map[string]string{
		"": `{}`,
		"COMMAND_METADATA = {\"read_only\": True}\n":                                                                `{"read_only":true}`,
		"# x\nCOMMAND_METADATA = {\n    'read_only': False,  # no\n    'inspects': ['config', 'diagnostics'],\n}\n": `{"inspects":["config","diagnostics"],"read_only":false}`,
		"COMMAND_METADATA = {\"inspects\": (\"config\",)}\n":                                                        `{"inspects":["config"]}`,
		"COMMAND_METADATA_X = 1\n":                                                                                  `{}`,
		"    COMMAND_METADATA = {\"read_only\": True}\n":                                                            `{}`,
	} {
		declared, _, err := pythonMetadata(source)
		got, _ := json.Marshal(declared, json.Deterministic(true))
		if err != nil || want == `{}` && len(declared) != 0 || want != `{}` && string(got) != want {
			t.Errorf("%q: %s %v", source, got, err)
		}
	}
	for _, source := range []string{
		"\ufeffCOMMAND_METADATA = {}\n",
		"COMMAND_METADATA = {\"read_only\": True}\nCOMMAND_METADATA = {}\n",
		"COMMAND_METADATA = dict(read_only=True)\n",
		"COMMAND_METADATA: dict = {\"read_only\": True}\n",
		"COMMAND_METADATA = {\"read_only\": True} | {\"read_only\": False}\n",
		"COMMAND_METADATA = {\"read_only\": True, \"read_only\": False}\n",
		"COMMAND_METADATA = {f\"read_only\": True}\n",
		"COMMAND_METADATA = {\"read_\" \"only\": True}\n",
	} {
		if _, _, err := pythonMetadata(source); err == nil {
			t.Errorf("%q was read", source)
		}
	}
	dir := t.TempDir()
	tupled := filepath.Join(dir, "tupled.py")
	write(t, tupled, "COMMAND_METADATA = {\"read_only\": True, \"inspects\": (\"config\",)}\n")
	if _, err := access(tupled); err == nil {
		t.Error("inspects as a tuple")
	}
}
