package commands

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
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
	configDir, identity := filepath.Join(dir, "config"), filepath.Join(dir, "identity")
	for _, m := range []struct{ id, name, active, kind string }{
		{"mika", "Mika", "true", "agent"},
		{"haru", "Haru", "true", "agent"},
		{"emi", "Emi", "false", "agent"},
		{"ken", "Ken", "true", "human"},
	} {
		write(t, filepath.Join(configDir, "team", "members", m.id, "member.yml"), "is_active: "+m.active+"\n")
		write(t, filepath.Join(identity, ".guildbotics", "config", "team", "members", m.id, "identity.yml"),
			"person_id: "+m.id+"\nname: "+m.name+"\nperson_type: "+m.kind+"\n")
	}
	load := func(configured string) config.Team {
		write(t, filepath.Join(configDir, "team", "project.yml"), "name: Test\ndefault_person_id: '"+configured+"'\n")
		loaded, err := config.LoadTeam(configDir, identity)
		if err != nil {
			t.Fatal(err)
		}
		return loaded
	}
	selected := func(tm config.Team, named *string) string {
		t.Helper()
		m, refusal := selectPerson(tm, named)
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
	without := func(tm config.Team, id string) config.Team {
		var kept []config.Member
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
	if _, refusal := selectPerson(without(tm, "mika"), nil); refusal == nil || refusal.Code != "person_selection_required" {
		t.Errorf("no active agent: %+v", refusal)
	}
	tm = load("mika")
	if selected(tm, nil) != "mika" || selected(tm, name("haru")) != "haru" {
		t.Error("the configured default, unless one is named")
	}
	if _, refusal := selectPerson(tm, name("unknown")); refusal == nil || refusal.Code != "person_not_found" {
		t.Errorf("unknown: %+v", refusal)
	}
	if _, refusal := selectPerson(load("removed"), nil); refusal == nil || refusal.Code != "person_not_found" {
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
	if _, refusal := selectPerson(tm, name("μικασ")); refusal == nil || refusal.Code != "person_not_found" {
		t.Errorf("a sigma that is not final: %+v", refusal)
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
