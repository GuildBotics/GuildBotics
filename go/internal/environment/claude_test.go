package environment

import (
	"encoding/json/v2"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"guildbotics/go/internal/vm"
)

const claudeTemplates = "../../../guildbotics/templates"

func TestARecipeInstallsOnlyTheAICLIsSelected(t *testing.T) {
	t.Parallel()
	all, err := LoadRecipe(claudeTemplates, []string{"codex", "claude", "grok"})
	if err != nil {
		t.Fatal(err)
	}
	clis := map[string]string{"codex": "@openai/codex", "claude": "@anthropic-ai/claude-code", "grok": "x.ai/cli"}
	names := []string{all.Name("")}
	check := func(recipe Recipe, err error, selected ...string) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		var scripts strings.Builder
		for _, step := range recipe.Steps {
			scripts.WriteString(step.Script)
		}
		for name, source := range clis {
			if strings.Contains(scripts.String(), source) != slices.Contains(selected, name) {
				t.Errorf("%q: installs %s: %v", selected, name, !slices.Contains(selected, name))
			}
		}
		// A snapshot with another selection is never taken for this one.
		if slices.Contains(names, recipe.Name("")) {
			t.Errorf("%q shares a snapshot", selected)
		}
		names = append(names, recipe.Name(""))
	}
	for _, selected := range [][]string{nil, {"claude"}, {"codex", "grok"}} {
		recipe, err := LoadRecipe(claudeTemplates, selected)
		check(recipe, err, selected...)
	}
	recipe, err := ClaudeRecipe(claudeTemplates)
	check(recipe, err, "claude")
	if _, err := LoadRecipe(claudeTemplates, []string{"codex", "fixture-cli"}); err == nil {
		t.Error("an unknown AI CLI was ignored")
	}
	// Codex cannot start with Debian's bubblewrap.
	for _, step := range all.Steps {
		if strings.Contains(step.Script, "bubblewrap") {
			t.Errorf("the shared recipe installs it in %s", step.Label)
		}
	}
}

// claudeBoot is a command's microVM as shape makes it, made Claude Code's.
func claudeBoot(t *testing.T, c Claude) (vm.Boot, vm.Process) {
	t.Helper()
	c.Domains = []string{"api.anthropic.com"}
	b := vm.Boot{
		Mounts: []vm.Mount{
			{Guest: CodeRoot, Host: t.TempDir(), Readonly: true}, {Guest: "/work/clones", Volume: "fixture-clones"},
		},
		Network: vm.Network{Domains: []string{"pypi.org"}, HostPorts: []uint16{4711}},
	}
	p := vm.Process{Env: map[string]string{
		"TZ": "UTC", "GUILDBOTICS_HOST_URL": "http://host", "ANTHROPIC_API_KEY": "fixture-key",
		"CLAUDE_CODE_OAUTH_TOKEN": "fixture-token", "CLAUDE_CODE_USE_BEDROCK": "1", "OPENAI_API_KEY": "fixture-key",
	}}
	if err := c.Apply(&b, &p); err != nil {
		t.Fatal(err)
	}
	return b, p
}

func volumeAt(b vm.Boot, guest string) string {
	i := slices.IndexFunc(b.Mounts, func(m vm.Mount) bool { return m.Guest == guest })
	return b.Mounts[i].Volume
}

func TestClaudeCodesStateIsOnePersonsOneContractOnThisDevice(t *testing.T) {
	t.Parallel()
	disks := func(c Claude) [2]string {
		b, _ := claudeBoot(t, c)
		if slices.ContainsFunc(b.Mounts, func(m vm.Mount) bool { return m.VolumePool }) {
			t.Error("another disk may stand in for a held one")
		}
		if volumeAt(b, anthropicRoot) != "" {
			t.Error("the profiles of other contracts are kept")
		}
		return [2]string{volumeAt(b, claudeRoot), volumeAt(b, claudeRoot+"/projects")}
	}
	mine := Claude{Person: "aki", Contract: "claude.ai", Conversations: "workspace/yuki"}
	first := disks(mine)
	// The microVM after it finds the same state.
	if again := disks(mine); again != first || first[0] == "" || first[1] == "" || first[0] == first[1] {
		t.Fatalf("%q, then %q", first, again)
	}
	for _, other := range []Claude{
		{Person: "mio", Contract: "claude.ai", Conversations: "workspace/yuki"},
		{Person: "aki", Contract: "console", Conversations: "workspace/yuki"},
	} {
		if got := disks(other); got[0] == first[0] || got[1] == first[1] {
			t.Errorf("%+v shares %q", other, got)
		}
	}
	// One login serves every member, but not their conversations.
	mine.Conversations = "workspace/kenji"
	if got := disks(mine); got[0] != first[0] || got[1] == first[1] {
		t.Errorf("another member's: %q", got)
	}
	mine.Conversations = ""
	if got := disks(mine); got[0] != first[0] || got[1] != "" {
		t.Errorf("a run without conversations: %q", got)
	}
}

func TestClaudeCodesMicroVMGivesItsToolsNeitherTheLoginNorItsNetwork(t *testing.T) {
	t.Parallel()
	b, p := claudeBoot(t, Claude{Person: "aki", Contract: "claude.ai"})
	for _, name := range []string{"ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN", "CLAUDE_CODE_USE_BEDROCK", "OPENAI_API_KEY"} {
		if _, told := p.Env[name]; told {
			t.Errorf("told %s", name)
		}
	}
	if p.Env["TZ"] != "UTC" || p.Env["GUILDBOTICS_HOST_URL"] == "" || p.Env["CLAUDE_CONFIG_DIR"] != claudeRoot ||
		p.Env["ANTHROPIC_CONFIG_DIR"] != anthropicRoot {
		t.Errorf("environment: %v", p.Env)
	}
	if b.User == "" || b.User == "root" || !slices.Equal(b.Network.Domains, []string{"pypi.org", "api.anthropic.com"}) ||
		b.Network.Unrestricted || !slices.Equal(b.Network.HostPorts, []uint16{4711}) {
		t.Errorf("%q, %+v", b.User, b.Network)
	}
	var settings struct {
		ManagedRules bool `json:"allowManagedPermissionRulesOnly"`
		ManagedHooks bool `json:"allowManagedHooksOnly"`
		Hooks        struct {
			SessionStart []struct {
				Hooks []struct {
					Type    string `json:"type"`
					Command string `json:"command"`
				} `json:"hooks"`
			} `json:"SessionStart"`
		} `json:"hooks"`
		Permissions struct {
			Bypass string   `json:"disableBypassPermissionsMode"`
			Allow  []string `json:"allow"`
			Deny   []string `json:"deny"`
		} `json:"permissions"`
		Sandbox struct {
			Enabled     bool  `json:"enabled"`
			Fail        bool  `json:"failIfUnavailable"`
			Unsandboxed *bool `json:"allowUnsandboxedCommands"`
			Filesystem  struct {
				Write  []string `json:"allowWrite"`
				Hidden []string `json:"denyRead"`
			} `json:"filesystem"`
			Network struct {
				Domains []string `json:"allowedDomains"`
				Managed bool     `json:"allowManagedDomainsOnly"`
			} `json:"network"`
		} `json:"sandbox"`
	}
	if err := json.Unmarshal([]byte(b.Setup[6]), &settings); err != nil {
		t.Fatal(err)
	}
	s := settings.Sandbox
	if !settings.ManagedRules || !settings.ManagedHooks || settings.Permissions.Bypass != "disable" ||
		!s.Enabled || !s.Fail || s.Unsandboxed == nil || *s.Unsandboxed || !s.Network.Managed {
		t.Errorf("a tool may leave the sandbox: %+v", settings)
	}
	// The turn waits for the CLI to print this before its work begins.
	policy, start := p.Env["GUILDBOTICS_CLAUDE_POLICY"], settings.Hooks.SessionStart
	if policy == "" || len(start) != 1 || len(start[0].Hooks) != 1 || start[0].Hooks[0].Type != "command" ||
		start[0].Hooks[0].Command != "echo "+policy {
		t.Errorf("%q is not what the CLI shows it applied: %+v", policy, start)
	}
	if slices.ContainsFunc(settings.Permissions.Allow, func(rule string) bool { return strings.HasPrefix(rule, "Bash") }) {
		t.Errorf("a CLI without its sandbox runs commands: %q", settings.Permissions.Allow)
	}
	if !slices.Equal(s.Network.Domains, []string{"pypi.org"}) || !slices.Equal(s.Filesystem.Write, []string{"/tmp", "/work/clones"}) {
		t.Errorf("the tools' reach: %+v", s)
	}
	if !slices.Contains(settings.Permissions.Deny, "Read(//proc/**)") {
		t.Error("the tools read the CLI's environment")
	}
	for _, path := range []string{claudeLoginDir, anthropicRoot, resolvedDir} {
		if !slices.Contains(s.Filesystem.Hidden, path) || !slices.Contains(settings.Permissions.Deny, "Read(/"+path+"/**)") {
			t.Errorf("the tools read %s", path)
		}
	}
}

func TestAnUnrestrictedNetworkGivesClaudeCodesToolsNone(t *testing.T) {
	t.Parallel()
	b := vm.Boot{Network: vm.Network{Unrestricted: true}}
	if err := (Claude{Person: "aki", Contract: "claude.ai"}).Apply(&b, &vm.Process{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.Setup[6], `"allowedDomains":[]`) {
		t.Error(b.Setup[6])
	}
}

func TestClaudeCodesMicroVMTakesNoStateOfAnotherTool(t *testing.T) {
	t.Parallel()
	for _, mount := range []vm.Mount{
		{Guest: GuestHome + "/.codex", Host: filepath.Join(t.TempDir(), "codex")},
		{Guest: claudeRoot, Volume: "fixture-login"}, {Guest: GuestHome, Volume: "fixture-home"},
	} {
		b := vm.Boot{Mounts: []vm.Mount{mount}}
		if err := (Claude{Person: "aki", Contract: "claude.ai"}).Apply(&b, &vm.Process{}); err == nil {
			t.Errorf("shares %s", mount.Guest)
		}
	}
}
