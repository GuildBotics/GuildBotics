package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"guildbotics/go/internal/base"
)

// guestFixture is a workspace whose team has the member tamo, its command
// roots, and the identity root.
func guestFixture(t *testing.T) (CommandRoots, string) {
	t.Helper()
	dir := t.TempDir()
	r := CommandRoots{Config: filepath.Join(dir, "workspace", ".guildbotics", "config"), Templates: filepath.Join(dir, "templates")}
	identity := filepath.Join(dir, "identity")
	put(t, r.Config, "team/project.yml", "language: fr\n")
	put(t, r.Config, "team/members/tamo/member.yml", "is_active: true\nprofile:\n  roles:\n    engineer: {}\n")
	put(t, identity, ".guildbotics/config/team/members/tamo/identity.yml", "person_id: tamo\nname: Tamo\n")
	return r, identity
}

func put(t *testing.T, root, name, content string) {
	t.Helper()
	putFile(t, filepath.Join(root, filepath.FromSlash(name)), content)
}

// resolved is the guest configuration of tamo as JSON values.
func resolved(t *testing.T, r CommandRoots, identity string) map[string]any {
	t.Helper()
	guest, err := ResolveGuest(r, filepath.Dir(filepath.Dir(r.Config)), identity, "tamo")
	if err != nil {
		t.Fatal(err)
	}
	data, err := base.EncodeJSON(guest)
	if err != nil {
		t.Fatal(err)
	}
	value, err := base.ParseJSON(data)
	if err != nil {
		t.Fatal(err)
	}
	return value.(map[string]any)
}

// at is the value at the keys of nested mappings.
func at(value any, keys ...string) any {
	for _, key := range keys {
		value = objectOf(value)[key]
	}
	return value
}

func brain(t *testing.T, r CommandRoots, config map[string]any) (map[string]any, error) {
	t.Helper()
	_, _, definition, err := resolveBrain(r, "tamo", config)
	return definition, err
}

func same(got, want any) bool { return reflect.DeepEqual(got, want) }

func TestMalformedGuestYAMLRetainsItsPathAndReasonForPlainDisplay(t *testing.T) {
	t.Parallel()
	r, identity := guestFixture(t)
	put(t, r.Config, "intelligences/brain_mapping.yml", "[")
	_, err := ResolveGuest(r, t.TempDir(), identity, "tamo")
	if want := filepath.Join(r.Config, "intelligences", "brain_mapping.yml") + ": Invalid configuration YAML"; err == nil || err.Error() != want {
		t.Errorf("%v", err)
	}
}

// Frozen python-host fea9e05a: load_person_slot_mapping, _yaml_dict,
// _cli_agent_definition, _parameters_of and validate_effort_overlay.
func TestSlotMappingsIgnoreNonObjectsAtEveryScope(t *testing.T) {
	t.Parallel()
	r, _ := guestFixture(t)
	for _, name := range []string{"brain", "model", "cli_agent"} {
		relative := "intelligences/" + name + "_mapping.yml"
		member := "team/members/tamo/" + relative
		for _, source := range []string{"", "null", "[]", "scalar", "{}"} {
			put(t, r.Templates, relative, "packaged: packaged\n")
			put(t, r.Config, relative, source)
			put(t, r.Config, member, "member: member\n")
			if got, err := slotMapping(r, "tamo", name); err != nil || !same(got, map[string]any{"member": "member"}) {
				t.Errorf("%s: team %q: %v %v", name, source, got, err)
			}
			put(t, r.Config, relative, "team: team\n")
			put(t, r.Config, member, source)
			if got, err := slotMapping(r, "tamo", name); err != nil || !same(got, map[string]any{"team": "team"}) {
				t.Errorf("%s: member %q: %v %v", name, source, got, err)
			}
		}
	}
}

func TestCLIDictionaryPopulationAndMissingFilesInheritShallowDefaults(t *testing.T) {
	t.Parallel()
	r, _ := guestFixture(t)
	put(t, r.Config, "intelligences/cli_agent_mapping.yml", "fast: cli_agents/claude/fast.yml\n")
	config := map[string]any{"kind": "ai_cli", "cli_agent": "fast"}
	slot, fallback := "intelligences/cli_agents/claude/fast.yml", "intelligences/cli_agents/claude/default.yml"
	for _, source := range []*string{nil, new(""), new("null"), new("[]"), new("scalar"), new("{}")} {
		put(t, r.Config, fallback, "parameters: {model: inherited}\neffort: {high: {value: inherited}}\n")
		if source != nil {
			put(t, r.Config, slot, *source)
		}
		definition, err := brain(t, r, config)
		if err != nil || !same(definition["parameters"], map[string]any{"model": "inherited"}) ||
			!same(definition["effort"], map[string]any{"high": map[string]any{"value": "inherited"}}) {
			t.Errorf("slot %v: %v %v", source, definition, err)
		}
		if source != nil {
			if err := os.Remove(filepath.Join(r.Config, slot)); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, source := range []string{"", "null", "[]", "scalar", "{}"} {
		put(t, r.Config, fallback, source)
		put(t, r.Config, slot, "parameters: {model: slot}\n")
		definition, err := brain(t, r, config)
		if err != nil || !same(definition["parameters"], map[string]any{"model": "slot"}) || !same(definition["effort"], map[string]any{}) {
			t.Errorf("default %q: %v %v", source, definition, err)
		}
	}
	for _, source := range []string{"null", "[]", "scalar", "{}"} {
		put(t, r.Config, slot, "parameters: "+source+"\neffort: null\n")
		definition, err := brain(t, r, config)
		if err != nil || !same(definition["parameters"], map[string]any{}) || !same(definition["effort"], map[string]any{}) {
			t.Errorf("parameters %q: %v %v", source, definition, err)
		}
	}
}

// slotKinds are the two kinds of slot whose definitions have an effort: the
// kind, its slot's key, its mapping, a definition's directory, and what a
// definition starts with.
var slotKinds = []struct{ kind, key, mapping, directory, prefix string }{
	{"model", "model", "model", "models/openai", "model_class: agno.models.openai.OpenAIChat\n"},
	{"ai_cli", "cli_agent", "cli_agent", "cli_agents/claude", ""},
}

func TestEffortPopulationIsNormalizedAndValidatedForModelAndCLI(t *testing.T) {
	t.Parallel()
	r, _ := guestFixture(t)
	for _, k := range slotKinds {
		relative := k.directory + "/fast.yml"
		put(t, r.Config, "intelligences/"+k.mapping+"_mapping.yml", "fast: "+relative+"\n")
		config := map[string]any{"kind": k.kind, k.key: "fast"}
		for _, effort := range []string{"null", "''", "{}", "{' HIGH ': {value: high}, ' Low ': {value: low}}"} {
			put(t, r.Config, "intelligences/"+relative, k.prefix+"parameters: null\neffort: "+effort+"\n")
			want := map[string]any{}
			if strings.Contains(effort, "HIGH") {
				want = map[string]any{"high": map[string]any{"value": "high"}, "low": map[string]any{"value": "low"}}
			}
			definition, err := brain(t, r, config)
			if err != nil || !same(definition["parameters"], map[string]any{}) || !same(definition["effort"], want) {
				t.Errorf("%s %s: %v %v", k.kind, effort, definition, err)
			}
		}
		for _, effort := range []string{"[]", "scalar", "{default: {}}", "{' DEFAULT ': {}}", "{medium: {}}", "{'': {}}", "{high: null}", "{low: []}"} {
			put(t, r.Config, "intelligences/"+relative, k.prefix+"effort: "+effort+"\n")
			if _, err := brain(t, r, config); err == nil {
				t.Errorf("%s accepted %s", k.kind, effort)
			}
		}
	}
}

func TestInheritedEffortIsValidatedAtModelAndCLISources(t *testing.T) {
	t.Parallel()
	r, _ := guestFixture(t)
	for _, k := range slotKinds {
		put(t, r.Config, "intelligences/"+k.mapping+"_mapping.yml", "fast: "+k.directory+"/fast.yml\n")
		put(t, r.Config, "intelligences/"+k.directory+"/fast.yml", k.prefix)
		for _, root := range []string{r.Templates, r.Config} {
			for _, effort := range []string{"{' HIGH ': {value: inherited}}", "{default: {}}", "scalar", "{high: null}"} {
				put(t, root, "intelligences/"+k.directory+"/default.yml", "effort: "+effort+"\n")
				definition, err := brain(t, r, map[string]any{"kind": k.kind, k.key: "fast"})
				if strings.Contains(effort, "HIGH") {
					if err != nil || !same(definition["effort"], map[string]any{"high": map[string]any{"value": "inherited"}}) {
						t.Errorf("%s %s: %v %v", k.kind, effort, definition, err)
					}
				} else if err == nil {
					t.Errorf("%s accepted inherited %s", k.kind, effort)
				}
			}
			if err := os.Remove(filepath.Join(root, "intelligences", k.directory, "default.yml")); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestOptionalDictionariesPreservePathGuardsAndYAMLErrors(t *testing.T) {
	t.Parallel()
	r, _ := guestFixture(t)
	for _, name := range []string{"brain", "model", "cli_agent"} {
		put(t, r.Config, "intelligences/"+name+"_mapping.yml", "broken: [")
		if _, err := slotMapping(r, "tamo", name); err == nil {
			t.Errorf("%s: a broken mapping", name)
		}
	}
	for _, relative := range []string{"../outside.yml", "/absolute.yml"} {
		if _, err := optionalDefinition(r, "tamo", relative); err == nil {
			t.Errorf("%s: read", relative)
		}
	}
	put(t, r.Config, "intelligences/cli_agent_mapping.yml", "fast: cli_agents/claude/fast.yml\n")
	for _, name := range []string{"fast", "default"} {
		put(t, r.Config, "intelligences/cli_agents/claude/"+name+".yml", "broken: [")
		if _, err := brain(t, r, map[string]any{"kind": "ai_cli", "cli_agent": "fast"}); err == nil {
			t.Errorf("%s: a broken definition", name)
		}
		if err := os.Remove(filepath.Join(r.Config, "intelligences", "cli_agents", "claude", name+".yml")); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAResolvedCommandSnapshotDoesNotReadChangedSettingsBetweenTurns(t *testing.T) {
	t.Parallel()
	r, identity := guestFixture(t)
	put(t, r.Config, "intelligences/brain_mapping.yml", "default: {kind: ai_cli, cli_agent: default}\n")
	put(t, r.Config, "intelligences/cli_agent_mapping.yml", "default: cli_agents/claude/default.yml\n")
	put(t, r.Config, "intelligences/cli_agents/claude/default.yml", "parameters: {model: initial}\n")
	put(t, r.Config, "commands/hello.md", "---\nbrain: default\n---\noriginal prompt\n")
	started, err := base.EncodeJSON(resolved(t, r, identity))
	if err != nil {
		t.Fatal(err)
	}
	put(t, r.Config, "intelligences/cli_agents/claude/default.yml", "parameters: {model: changed}\n")
	put(t, r.Config, "team/project.yml", "language: ja\n")
	for range 2 {
		guest, err := base.ParseJSON(started)
		if err != nil {
			t.Fatal(err)
		}
		if at(guest, "language") != "fr" || at(guest, "brains", "default", "definition", "parameters", "model") != "initial" {
			t.Errorf("%v", guest)
		}
	}
	next := resolved(t, r, identity)
	if at(next, "language") != "ja" || at(next, "brains", "default", "definition", "parameters", "model") != "changed" {
		t.Errorf("%v", next)
	}
}

func TestCLISlotsInheritAbsentKeysButPreserveExplicitEmptyOverlays(t *testing.T) {
	t.Parallel()
	r, identity := guestFixture(t)
	put(t, r.Config, "intelligences/brain_mapping.yml", "fast: {kind: ai_cli, cli_agent: fast}\n")
	put(t, r.Config, "intelligences/cli_agent_mapping.yml", "fast: cli_agents/claude/fast.yml\n")
	put(t, r.Templates, "intelligences/cli_agents/claude/default.yml", "parameters: {model: default}\neffort: {high: {effort: high}}\n")
	for _, c := range []struct {
		content            string
		parameters, effort map[string]any
	}{
		{"parameters: {model: fast}\n", map[string]any{"model": "fast"}, map[string]any{"high": map[string]any{"effort": "high"}}},
		{"effort: {}\n", map[string]any{"model": "default"}, map[string]any{}},
	} {
		put(t, r.Config, "intelligences/cli_agents/claude/fast.yml", c.content)
		value := resolved(t, r, identity)
		if !same(at(value, "brains", "fast", "definition", "parameters"), c.parameters) ||
			!same(at(value, "brains", "fast", "definition", "effort"), c.effort) {
			t.Errorf("%q: %v", c.content, at(value, "brains"))
		}
	}
}

func TestCLIDefinitionDoesNotRequireAnOptionalToolDefault(t *testing.T) {
	t.Parallel()
	r, _ := guestFixture(t)
	put(t, r.Config, "intelligences/cli_agent_mapping.yml", "fast: cli_agents/claude/fast.yml\n")
	put(t, r.Config, "intelligences/cli_agents/claude/fast.yml", "parameters: {model: custom}\n")
	definition, err := brain(t, r, map[string]any{"kind": "ai_cli", "cli_agent": "fast"})
	if err != nil || at(definition, "parameters", "model") != "custom" || !same(definition["effort"], map[string]any{}) {
		t.Errorf("%v %v", definition, err)
	}
}

func TestModelEffortReachesPackagedDefaultAndRespectsExplicitEmpty(t *testing.T) {
	t.Parallel()
	r, identity := guestFixture(t)
	put(t, r.Config, "intelligences/brain_mapping.yml", "default: {kind: model, model: default}\n")
	model := "model_class: agno.models.openai.OpenAIChat\nparameters: {id: fixture}\n"
	put(t, r.Templates, "intelligences/models/openai/default.yml", model+"effort: {high: {reasoning_effort: high}}\n")
	put(t, r.Config, "intelligences/models/openai/default.yml", model)
	for _, filename := range []string{"default", "fast"} {
		put(t, r.Config, "intelligences/model_mapping.yml", "default: models/openai/"+filename+".yml\n")
		for _, explicitEmpty := range []bool{false, true} {
			content, want := model, map[string]any{"high": map[string]any{"reasoning_effort": "high"}}
			if explicitEmpty {
				content, want = model+"effort: {}\n", map[string]any{}
			}
			put(t, r.Config, "intelligences/models/openai/"+filename+".yml", content)
			if got := at(resolved(t, r, identity), "brains", "default", "definition", "effort"); !same(got, want) {
				t.Errorf("%s %v: %v", filename, explicitEmpty, got)
			}
		}
	}
}

func TestEveryMappingSelectsTeamFileBeforeMemberOverlay(t *testing.T) {
	t.Parallel()
	r, _ := guestFixture(t)
	for _, name := range []string{"brain", "model", "cli_agent"} {
		relative := "intelligences/" + name + "_mapping.yml"
		put(t, r.Templates, relative, "template_only: template\ncommon: template\n")
		put(t, r.Config, relative, "team_only: team\ncommon: team\n")
		put(t, r.Config, "team/members/tamo/"+relative, "member_only: member\ncommon: member\n")
		slots, err := slotMapping(r, "tamo", name)
		if want := map[string]any{"common": "member", "team_only": "team", "member_only": "member"}; err != nil || !same(slots, want) {
			t.Errorf("%s: %v %v", name, slots, err)
		}
	}
}

func TestWorkspaceMappingShadowsTemplatesAndInvalidSlotsAreDeferred(t *testing.T) {
	t.Parallel()
	r, identity := guestFixture(t)
	put(t, r.Templates, "intelligences/brain_mapping.yml", "template_only: {kind: model, model: missing}\n")
	put(t, r.Config, "intelligences/brain_mapping.yml", "broken: {kind: unknown}\n")
	put(t, r.Config, "team/members/tamo/intelligences/brain_mapping.yml", "member: {kind: model, model: missing}\n")
	put(t, r.Config, "commands/hello.py", "def main(context): return 'ok'\n")
	value := resolved(t, r, identity)
	if at(value, "brains", "template_only") != nil || at(value, "brains", "broken", "kind") != "invalid" ||
		at(value, "brains", "broken", "definition", "error") != "Unsupported brain kind" ||
		at(value, "brains", "member", "kind") != "invalid" {
		t.Errorf("%v", at(value, "brains"))
	}
	if hello, _ := at(value, "commands", "hello").(string); !strings.HasSuffix(hello, "hello.py") {
		t.Errorf("%v", at(value, "commands"))
	}
}

func TestRolesUseLocalizedDefaultThenWorkspaceExtrasAndNonemptyOverrides(t *testing.T) {
	t.Parallel()
	r, identity := guestFixture(t)
	put(t, r.Templates, "roles/default.en.yml", "roles: {engineer: {summary: English, description: Default}}\n")
	put(t, r.Templates, "roles/extra.fr.yml", "roles: {engineer: {summary: Ignored template extra}}\n")
	put(t, r.Config, "roles/default.yml", "roles: {engineer: {summary: Unlocalized}}\n")
	put(t, r.Config, "roles/extra.fr.yml", "roles: {engineer: {summary: '', description: Workspace}}\n")
	engineer := func() any { return at(resolved(t, r, identity), "member", "roles", "engineer") }
	if got := engineer(); at(got, "summary") != "English" || at(got, "description") != "Workspace" || at(got, "id") != "engineer" {
		t.Errorf("%v", got)
	}
	put(t, r.Config, "roles/default.fr.yml", "roles: {engineer: {summary: French, description: Localized}}\n")
	if got := at(engineer(), "summary"); got != "French" {
		t.Errorf("%v", got)
	}
	for _, path := range []string{filepath.Join(r.Config, "roles", "default.fr.yml"), filepath.Join(r.Templates, "roles", "default.en.yml")} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	if got := at(engineer(), "summary"); got != "Unlocalized" {
		t.Errorf("%v", got)
	}
}

func TestGuestSlotsAndCommandsAreResolvedOnTheHost(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	r := CommandRoots{Config: filepath.Join(dir, "workspace", ".guildbotics", "config"), Templates: filepath.Join(dir, "templates")}
	identity := filepath.Join(dir, "identity")
	put(t, r.Config, "team/project.yml", "language: ja\n")
	put(t, r.Config, "team/members/tamo/member.yml", "is_active: true\n")
	put(t, identity, ".guildbotics/config/team/members/tamo/identity.yml", "person_id: tamo\nname: Tamo\n")
	put(t, r.Templates, "intelligences/brain_mapping.yml", "default:\n  kind: model\n  model: default\n")
	put(t, r.Templates, "intelligences/model_mapping.yml", "default: models/openai/default.yml\n")
	model := "model_class: agno.models.openai.OpenAIChat\nparameters:\n  id: fixture\n"
	put(t, r.Templates, "intelligences/models/openai/default.yml", model)
	put(t, r.Templates, "commands/probe.en.py", "def main(context): return 1\n")
	put(t, r.Config, "commands/probe.ja.py", "def main(context): return 2\n")
	data := resolved(t, r, identity)
	if at(data, "language") != "ja" || at(data, "member", "person_id") != "tamo" ||
		at(data, "brains", "default", "definition", "parameters", "id") != "fixture" ||
		at(data, "commands", "probe") != filepath.Join(r.Config, "commands", "probe.ja.py") {
		t.Errorf("%v", data)
	}
	member := "team/members/tamo/intelligences/models/openai/default.yml"
	put(t, r.Config, member, strings.ReplaceAll(model, "fixture", "member"))
	if got := at(resolved(t, r, identity), "brains", "default", "definition", "parameters", "id"); got != "member" {
		t.Errorf("%v", got)
	}
	put(t, r.Config, member, strings.ReplaceAll(model, "agno.models.openai.OpenAIChat", "other.UnsafeModel"))
	if got := at(resolved(t, r, identity), "brains", "default", "definition", "error"); got != "Unsupported inference model_class" {
		t.Errorf("%v", got)
	}
}

func TestJevBrainsDoNotHideCLIRequirements(t *testing.T) {
	t.Parallel()
	r, _ := guestFixture(t)
	put(t, r.Config, "intelligences/cli_agent_mapping.yml", "default: cli_agents/codex/default.yml\n")
	put(t, r.Config, "intelligences/brain_mapping.yml", "chat_decision: {kind: jev, model: jev-latest}\nagent: {kind: ai_cli, cli_agent: default}\n")
	tool := func(slot string) string {
		tool, cli, err := BrainTool(r, "tamo", slot)
		return fmt.Sprintf("%s %v %v", tool, cli, err)
	}
	if got := tool("chat_decision"); got != " false <nil>" {
		t.Error(got)
	}
	if got := tool("agent"); got != "codex true <nil>" {
		t.Error(got)
	}
	put(t, r.Config, "intelligences/brain_mapping.yml", "chat_decision: {kind: jev}\n")
	if _, _, err := BrainTool(r, "tamo", "chat_decision"); err == nil {
		t.Error("a jev brain without a model")
	}
}
