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
	"guildbotics/go/internal/environment/choicetest"
	"guildbotics/go/internal/vm"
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
	// The terms precede the review and advice, without the internal route list.
	for language, said := range map[string][]string{
		"en": {"runs in your own environment", "Login kept by the Hub [Prohibited by the terms / Hold off for now]"},
		"ja": {"ご自身の環境で動く", "Hub へのログイン保存 [規約で禁止 / 見合わせ]"},
	} {
		for tool, wanted := range map[string][]string{
			"codex":  {"0.180.0", " <https://learn.chatgpt.com/docs/pricing>"},
			"claude": {"2.1.358", " <https://code.claude.com/docs/en/data-usage>\n"},
			"grok":   {"1.0.122", " <https://docs.grok.com/build/enterprise#zero-data-retention>", " <https://spacexsi.com/legal/brand-guidelines>\n"},
		} {
			out, errOut, err := run(language, "terms", tool)
			first, version, advice := strings.Index(out, " <https://"), strings.Index(out, wanted[0]), strings.Index(out, said[0])
			count := map[string]int{"codex": 10, "claude": 8, "grok": 12}[tool]
			if first < 0 || strings.Count(out, wanted[0]) != 1 || version <= first || advice <= version || strings.Count(out, " <https://") != count || strings.Contains(out, said[1]) {
				t.Errorf("%s %s: unexpected terms order or links", language, tool)
			}
			if err != nil || strings.Contains(out, "#####") || strings.Contains(out, "**") || strings.Contains(out, "](") {
				t.Errorf("%s %s: %v %s%s", language, tool, err, out, errOut)
			}
			for _, want := range append(wanted, said[0]) {
				if !strings.Contains(out, want) {
					t.Errorf("%s %s: no %q in %s", language, tool, want, out)
				}
			}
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
		_, shown, found := strings.Cut(terms, "guildbotics environment select "+tool+" ")
		if !found {
			t.Fatal(terms)
		}
		shown, _, _ = strings.Cut(shown, "`")
		return append([]string{"select", tool}, strings.Fields(shown)...)
	}
	choose := offered("codex")
	if slices.Contains(choose, "--login") {
		t.Fatal(choose)
	}
	stale := slices.Clone(choose)
	stale[slices.Index(stale, "--judgment")+1] = "stale"
	if _, _, err := run("en", stale...); err == nil {
		t.Error("chosen under terms never shown")
	}
	build()
	data := filepath.Join(env.Home, "machine", "data")
	choicetest.Download(t, data, "", "codex")
	for _, language := range []string{"ja", "en"} {
		want := base.T(language, "intelligences.agent_environment.tool.login_required", "tool", "Codex")
		if out, _, err := run(language, "terms", "codex"); err != nil || !strings.Contains(out, want) {
			t.Errorf("%v %s", err, out)
		}
	}
	if out, errOut, err := run("en", choose...); err != nil {
		t.Fatal(err, out, errOut)
	}
	build("codex")
	// Once it is chosen, they also tell how to stop it.
	stop := "guildbotics environment select codex`"
	if out, _, err := run("en", "terms", "codex"); err != nil || !strings.Contains(out, stop) {
		t.Errorf("%v %s", err, out)
	}
	if out, errOut, err := run("en", "select", "codex"); err != nil {
		t.Fatal(err, out, errOut)
	}
	if out, _, err := run("en", "terms", "codex"); err != nil || strings.Contains(out, stop) {
		t.Errorf("%v %s", err, out)
	}
	build()
	grok := offered("grok")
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
	if out, _, err := run("en", "terms", "claude"); err != nil || !strings.Contains(out, "environment login claude --local --action delete`") {
		t.Errorf("%v %s", err, out)
	}
	build("grok")
	choices, err := environment.ReadChoices(data, "")
	if err != nil {
		t.Fatal(err)
	}
	for tool, machine := range map[string]string{"grok": environment.HubMachine, "claude": "studio-runner"} {
		if view := choices.View(tool); view.Login != (tool == "grok") || view.Outdated || !slices.Equal(view.Machines, []string{machine}) || choices.Allowed(machine, tool, tool) != nil {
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

// A login that has no environment to run in names the command that builds it,
// for the workspace of the login.
func TestALoginWithoutAnEnvironmentTellsTheCommandThatBuildsIt(t *testing.T) {
	t.Parallel()
	env := cliTestEnv(t)
	env = env.With("GUILDBOTICS_HOME", filepath.Join(env.Home, "machine"))
	data := filepath.Join(env.Home, "machine", "data")
	// The placeholder runtime files are not run: the login stops before.
	for _, path := range vm.RuntimeFiles(filepath.Join(data, "msb")) {
		writeFixture(t, path, "runtime", 0o755)
	}
	choicetest.Choose(t, data, "", "codex")
	// Test binaries have no source tree, so the templates resolve from here.
	pkg, err := filepath.Abs(filepath.Join("..", "..", "..", "guildbotics"))
	if err != nil {
		t.Fatal(err)
	}
	for _, language := range []string{"en", "ja"} {
		workspace := filepath.Join(env.Home, "workspace "+language)
		writeFixture(t, filepath.Join(workspace, workspaceProject), "language: "+language+"\n", 0o600)
		writeFixture(t, filepath.Join(workspace, ".guildbotics", "config", "intelligences", "agent_environment.yml"), "dns: {nameservers: [1.1.1.1]}\n", 0o600)
		cmd := basetest.Command(t, "guildbotics", env, "environment", "--workspace", workspace, "login", "codex")
		cmd.Dir = pkg
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatalf("logged in without an environment: %s", out)
		}
		for _, want := range []string{
			base.T(language, "intelligences.agent_environment.snapshot.missing"),
			"`guildbotics environment build --workspace '" + workspace + "'`",
		} {
			if !strings.Contains(string(out), want) {
				t.Errorf("no %q in %s", want, out)
			}
		}
	}
}
