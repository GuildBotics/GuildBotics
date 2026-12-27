//go:build unix

package hubcli

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/environment"
)

// The tool commands speak the language of the workspace's own project: neither
// one outside its settings nor one that never answers is read.
func TestToolCommandsReadTheLanguageOnlyFromTheWorkspacesProject(t *testing.T) {
	t.Parallel()
	env := cliTestEnv(t).With("LANGUAGE", "en")
	env = env.With("GUILDBOTICS_HOME", filepath.Join(env.Home, "machine"))
	workspace, outside := filepath.Join(env.Home, "workspace"), filepath.Join(env.Home, "outside.yml")
	project := filepath.Join(workspace, workspaceProject)
	writeFixture(t, project, "language: ja\n", 0o600)
	writeFixture(t, outside, "language: ja\n", 0o600)
	for _, stored := range []struct {
		name, said string
		replace    func() error
	}{
		{"own", "保存されていません", func() error { return nil }},
		{"outside", "No login for Codex", func() error { return os.Symlink(outside, project) }},
		{"pipe", "No login for Codex", func() error { return syscall.Mkfifo(project, 0o600) }},
	} {
		if stored.name != "own" {
			if err := os.Remove(project); err != nil {
				t.Fatal(err)
			}
		}
		if err := stored.replace(); err != nil {
			t.Fatal(err)
		}
		cmd := basetest.Command(t, "guildbotics", env, "environment", "--workspace", workspace, "usage", "codex")
		var out strings.Builder
		cmd.Stdout, cmd.Stderr = &out, &out
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		waited := time.AfterFunc(30*time.Second, func() { _ = cmd.Process.Kill() })
		err := cmd.Wait()
		waited.Stop()
		if err == nil || !strings.Contains(out.String(), stored.said) {
			t.Errorf("%s: %v %s", stored.name, err, out.String())
		}
	}
}

// A person reads a tool's terms before anything is installed, chooses it with
// what they were shown, and a build downloads only what they chose.
func TestAToolIsChosenByItsTermsBeforeItIsDownloaded(t *testing.T) {
	t.Parallel()
	env := cliTestEnv(t)
	env = env.With("GUILDBOTICS_HOME", filepath.Join(env.Home, "machine"))
	workspace := filepath.Join(env.Home, "workspace")
	writeFixture(t, filepath.Join(workspace, workspaceProject), "language: ja\n", 0o600)
	run := func(language string, args ...string) (string, string, error) {
		cmd := basetest.Command(t, "guildbotics", env.With("LANGUAGE", language), append([]string{"environment"}, args...)...)
		var out, errOut strings.Builder
		cmd.Stdout, cmd.Stderr = &out, &errOut
		err := cmd.Run()
		return out.String(), errOut.String(), err
	}
	for language, said := range map[string]string{
		"en": "Login kept by the Hub [Prohibited by the terms / Hold off for now]",
		"ja": "Hub へのログイン保存 [規約で禁止 / 見合わせ]",
	} {
		if out, errOut, err := run(language, "terms", "claude"); err != nil || !strings.Contains(out, said) ||
			!strings.Contains(out, "https://code.claude.com/docs/en/costs") || !strings.Contains(out, "https://code.claude.com/docs/en/data-usage") {
			t.Errorf("%s: %v %s%s", language, err, out, errOut)
		}
	}
	if out, _, err := run("en", "terms", "unknown"); err == nil || out != "" {
		t.Errorf("unknown: %v %s", err, out)
	}
	// The device has no runtime, so the build stops after telling.
	build := func(told ...string) {
		t.Helper()
		_, errOut, err := run("en", "--workspace", workspace, "build")
		if err == nil {
			t.Error("the build ran")
		}
		for _, tool := range []string{"codex", "claude", "grok"} {
			if strings.Contains(errOut, "guildbotics environment terms "+tool) != slices.Contains(told, tool) {
				t.Errorf("want %v told: %s", told, errOut)
			}
		}
	}
	build()
	// The terms end with the command that chooses all they offer here.
	offered := func(tool string) []string {
		t.Helper()
		terms, _, err := run("en", "terms", tool)
		if err != nil {
			t.Fatal(err)
		}
		_, shown, found := strings.Cut(terms, "guildbotics environment select ")
		if !found {
			t.Fatal(terms)
		}
		shown, _, _ = strings.Cut(shown, "`")
		return append([]string{"select"}, strings.Fields(shown)...)
	}
	choose := offered("codex")
	stale := slices.Clone(choose)
	stale[slices.Index(stale, "--judgment")+1] = "stale"
	if _, _, err := run("en", stale...); err == nil {
		t.Error("chosen under terms never shown")
	}
	build()
	if out, errOut, err := run("en", choose...); err != nil {
		t.Fatal(err, out, errOut)
	}
	build("codex")
	if out, errOut, err := run("en", "select", "codex"); err != nil {
		t.Fatal(err, out, errOut)
	}
	build()
	// Grok Build is left to the person too, but for the runs anyone who posts
	// could start.
	grok := offered("grok")
	if out, errOut, err := run("en", append(slices.Clone(grok), "--use", "others")...); err == nil || !strings.Contains(errOut, "Runs others can start by posting") {
		t.Errorf("chosen for others: %v %s%s", err, out, errOut)
	}
	build()
	if out, errOut, err := run("en", grok...); err != nil {
		t.Fatal(err, out, errOut)
	}
	build("grok")
	// Claude Code signs in by itself on each machine: it needs no Hub, and is
	// not in the environment the others share.
	claude := offered("claude")
	claude[slices.Index(claude, "--machine")+1] = "studio-runner"
	if out, errOut, err := run("en", claude...); err != nil {
		t.Fatal(err, out, errOut)
	}
	build("grok")
	choices, err := environment.ReadChoices(filepath.Join(env.Home, "machine", "data"), "")
	if err != nil {
		t.Fatal(err)
	}
	for tool, want := range map[string]struct {
		uses    []string
		machine string
	}{
		"grok":   {[]string{"login", "own", "scheduled", "read"}, environment.HubMachine},
		"claude": {[]string{"own", "scheduled", "read"}, "studio-runner"},
	} {
		if view := choices.View(tool); !slices.Equal(view.Uses, want.uses) || !slices.Equal(view.Machines, []string{want.machine}) {
			t.Errorf("%s: %+v", tool, view)
		}
	}
	// The Hub keeps no login of it, whatever an earlier version kept.
	own := func(language string) string {
		return base.T(language, "intelligences.agent_environment.tool.own_login", "tool", "Claude Code", "command", "guildbotics environment login claude --local")
	}
	if out, _, err := run("en", "--workspace", workspace, "status"); err != nil || !strings.Contains(out, "claude: "+own("en")+"\n") {
		t.Errorf("status: %v %s", err, out)
	}
	for _, action := range []string{"login", "usage"} {
		if _, errOut, err := run("en", "--workspace", workspace, action, "claude"); err == nil || !strings.Contains(errOut, own("ja")) {
			t.Errorf("%s: %v %s", action, err, errOut)
		}
	}
	if tools := choices.Tools("studio-runner"); len(tools) != 0 {
		t.Errorf("the machine's shared environment has %v", tools)
	}
}
