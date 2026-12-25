package api_test

import (
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"guildbotics/go/internal/config"
	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/servertest"
)

const intelligencePath = api.Prefix + "/config/intelligences"

func intelligenceFixture(t *testing.T, noWorkspace bool) *servertest.Fixture {
	t.Helper()
	f := servertest.New(t, servertest.Options{
		NoWorkspace: noWorkspace, Package: must(filepath.Abs("../../../../guildbotics")),
	})
	if !noWorkspace {
		writeIntelligenceFixture(t, f, "team/project.yml", "name: Fixture\nlanguage: en\n")
		writeIntelligenceFixture(t, f, "intelligences/model_mapping.yml", "default: models/openai/default.yml\n")
	}
	return f
}

func writeIntelligenceFixture(t *testing.T, f *servertest.Fixture, name, body string) {
	t.Helper()
	path := filepath.Join(f.Workspace(), ".guildbotics", "config", filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func expectIntelligence(t *testing.T, result servertest.Response, status int) map[string]any {
	t.Helper()
	if result.Status != status {
		t.Fatalf("status %d, want %d: %s", result.Status, status, result.Body)
	}
	return result.JSON(t)
}

func saveIntelligence(t *testing.T, f *servertest.Fixture, form map[string]any, status int) map[string]any {
	t.Helper()
	form["config_dir"] = filepath.Join(f.Workspace(), ".guildbotics", "config")
	return expectIntelligence(t, f.Call(t, "PUT", intelligencePath, form), status)
}

func TestIntelligenceHTTPReadsSavesAndResetsMemberDifferences(t *testing.T) {
	t.Parallel()
	f := intelligenceFixture(t, false)
	read := expectIntelligence(t, f.Call(t, "GET", intelligencePath, nil), 200)
	revisions := read["revisions"].(map[string]any)
	if revisions["intelligences/model_mapping.yml"] == nil ||
		read["filesystem_grants"] != nil || read["local_grants"] != nil {
		t.Fatalf("settings payload: %v", read)
	}
	read["model_mapping"].(map[string]any)["default"] = "models/openai/gpt-5-mini.yml"
	read["expected_revisions"] = revisions
	team := saveIntelligence(t, f, read, 200)
	reread := expectIntelligence(t, f.Call(t, "GET", intelligencePath, nil), 200)
	if !reflect.DeepEqual(team["revisions"], reread["revisions"]) {
		t.Fatalf("save revisions %v, read %v", team["revisions"], reread["revisions"])
	}
	person := intelligencePath + "?person_id=alice"
	inherited := expectIntelligence(t, f.Call(t, "GET", person, nil), 200)
	if inherited["inherited"] != true || inherited["model_mapping"].(map[string]any)["default"] != "models/openai/gpt-5-mini.yml" {
		t.Fatalf("inherited settings: %v", inherited)
	}
	for _, item := range inherited["brain_mapping"].([]any) {
		row := item.(map[string]any)
		if row["name"] == "default" {
			row["engine"], row["target"] = "llm", "anthropic"
		}
	}
	saveIntelligence(t, f, inherited, 200)
	dir := filepath.Join(f.Workspace(), ".guildbotics", "config", "team", "members", "alice", "intelligences")
	items, err := os.ReadDir(dir)
	if err != nil || len(items) != 1 || items[0].Name() != "brain_mapping.yml" {
		t.Fatalf("member difference: %v %v", items, err)
	}
	saved := expectIntelligence(t, f.Call(t, "GET", person, nil), 200)
	if saved["inherited"] != false {
		t.Fatalf("saved member: %v", saved)
	}
	saveIntelligence(t, f, map[string]any{"person_id": "alice", "inherit_team_defaults": true}, 200)
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("member override remains: %v", err)
	}
}

func TestIntelligenceHTTPRefusesStaleContentAndMembership(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"intelligences/model_mapping.yml", "intelligences/models/openai/another.yml"} {
		t.Run(change, func(t *testing.T) {
			f := intelligenceFixture(t, false)
			read := expectIntelligence(t, f.Call(t, "GET", intelligencePath, nil), 200)
			writeIntelligenceFixture(t, f, change, "default: models/openai/newer.yml\n")
			changed := saveIntelligence(t, f, map[string]any{
				"expected_revisions": read["revisions"], "model_mapping": map[string]string{"default": "must-not-save"},
			}, 409)
			if changed["code"] != "config_changed" {
				t.Fatalf("stale body: %v", changed)
			}
		})
	}
}

// However a definition's path is written, a save keeps the file it wrote and
// removes only the overrides it no longer has.
func TestIntelligenceSaveKeepsTheDefinitionItWroteUnderAnotherSpelling(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"models//openai/custom.yml", "models/alias/custom.yml"} {
		f := intelligenceFixture(t, false)
		const own = "team/members/alice/intelligences/models/openai/"
		writeIntelligenceFixture(t, f, own+"custom.yml", "parameters: {id: own}\n")
		writeIntelligenceFixture(t, f, own+"dropped.yml", "parameters: {id: dropped}\n")
		writeIntelligenceFixture(t, f, "intelligences/models/openai/custom.yml", "parameters: {id: team}\n")
		dir := filepath.Join(f.Workspace(), ".guildbotics", "config", filepath.FromSlash(own))
		if strings.Contains(path, "alias") {
			if runtime.GOOS == "windows" {
				continue // the link is a Unix one
			}
			for _, models := range []string{filepath.Dir(dir), filepath.Join(f.Workspace(), ".guildbotics", "config", "intelligences", "models")} {
				if err := os.Symlink("openai", filepath.Join(models, "alias")); err != nil {
					t.Fatal(err)
				}
			}
		}
		saveIntelligence(t, f, map[string]any{"person_id": "alice", "models": []any{map[string]any{
			"path": path, "provider": "openai",
			"model_class": "agno.models.openai.OpenAIChat", "parameters": map[string]any{"id": "changed"},
		}}}, 200)
		if data, err := os.ReadFile(filepath.Join(dir, "custom.yml")); err != nil || !strings.Contains(string(data), "changed") {
			t.Errorf("%s: the saved definition: %q, %v", path, data, err)
		}
		if _, err := os.Stat(filepath.Join(dir, "dropped.yml")); !os.IsNotExist(err) {
			t.Errorf("%s: the dropped definition: %v", path, err)
		}
	}
}

// configTree is every file and link of the config, with what it holds.
func configTree(t *testing.T, f *servertest.Fixture) map[string]string {
	t.Helper()
	root, tree := filepath.Join(f.Workspace(), ".guildbotics", "config"), map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		held := "directory"
		if entry.Type()&fs.ModeSymlink != 0 {
			held, err = os.Readlink(path)
		} else if !entry.IsDir() {
			var data []byte
			data, err = os.ReadFile(path)
			held = string(data)
		}
		name, _ := filepath.Rel(root, path)
		tree[filepath.ToSlash(name)] = held
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

// A member's save or return to the team's settings changes that member's
// only: where a link makes them the team's or another member's too, it is
// refused with nothing changed, unless all it does is remove the link.
func TestMemberIntelligenceChangesLeaveTheTeamAndOtherMembersAlone(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the links are Unix ones")
	}
	t.Parallel()
	const members = "team/members/"
	const alice, bob = members + "alice/intelligences", members + "bob/intelligences"
	const mapping, custom = "/model_mapping.yml", "/models/openai/custom.yml"
	const toTeam = "../../../../intelligences"
	for _, test := range []struct {
		name          string
		links         map[string]string
		save, inherit int
	}{
		{"the team's settings", map[string]string{alice: "../../../intelligences"}, 400, 200},
		{"the team's definitions", map[string]string{alice + "/models": toTeam + "/models"}, 400, 200},
		{"the team's file", map[string]string{alice + mapping: toTeam + mapping}, 200, 200},
		{"another member", map[string]string{members + "alice": "bob"}, 400, 400},
		{"another member's link", map[string]string{bob: "../alice/intelligences"}, 400, 400},
		{"another member's file link", map[string]string{bob + mapping: "../../alice/intelligences" + mapping}, 400, 400},
		{"the team's link", map[string]string{"intelligences/models": "../" + alice + "/models"}, 400, 400},
		{"a directory of its own", map[string]string{members + "alice": "../alice"}, 200, 200},
		// Others read their settings by way of the member's, wherever they end.
		{"another member's link through a file link", map[string]string{
			bob + mapping: "../../alice/intelligences" + mapping, alice + mapping: toTeam + mapping}, 400, 400},
		{"another member's link through a directory link", map[string]string{
			bob + mapping: "../../alice/intelligences" + mapping, alice: "../../../intelligences"}, 400, 400},
		{"another member's link through a directory", map[string]string{
			bob + mapping: "../../alice/intelligences/../../../../intelligences" + mapping}, 400, 400},
		{"the team's link through a file link", map[string]string{
			"intelligences" + custom: "../../../" + alice + custom, alice + custom: "../../../../bob/intelligences" + custom}, 400, 400},
		{"another member's link past the member's", map[string]string{
			bob + mapping: toTeam + mapping, alice + mapping: toTeam + mapping}, 200, 200},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			for operation, status := range map[string]int{"save": test.save, "inherit": test.inherit} {
				f := intelligenceFixture(t, false)
				linked := func(name string) bool {
					for link := range test.links {
						if strings.HasPrefix(name+"/", link+"/") {
							return true
						}
					}
					return false
				}
				for _, scope := range []string{"intelligences", alice, bob, "team/alice/intelligences"} {
					for _, file := range []string{mapping, custom} {
						if name := scope + file; !linked(name) {
							writeIntelligenceFixture(t, f, name, "default: models/openai/custom.yml\n")
						}
					}
				}
				for name, target := range test.links {
					link := filepath.Join(f.Workspace(), ".guildbotics", "config", filepath.FromSlash(name))
					if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(target, link); err != nil {
						t.Fatal(err)
					}
				}
				want := configTree(t, f)
				form := map[string]any{"person_id": "alice", "inherit_team_defaults": true}
				if operation == "save" {
					// The team's own values, so that the member's files are to go.
					form = map[string]any{"person_id": "alice", "models": []any{},
						"model_mapping": map[string]string{"default": "models/openai/custom.yml"}}
				}
				answer := saveIntelligence(t, f, form, status)
				if status == 200 {
					own := alice
					if linked(members + "alice") {
						own = "team/alice/intelligences"
					}
					maps.DeleteFunc(want, func(name, _ string) bool { return strings.HasPrefix(name+"/", own+"/") })
				} else if answer["code"] != "intelligences_shared" {
					t.Errorf("%s: %v", operation, answer)
				}
				if got := configTree(t, f); !reflect.DeepEqual(got, want) {
					t.Errorf("%s left %v\nwant %v", operation, got, want)
				}
			}
		})
	}
}

// What else a member's directory holds does not stop another's change, not
// even a name no config file has.
func TestMemberIntelligenceChangesIgnoreUnrelatedFiles(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("only Linux keeps a name that is not UTF-8")
	}
	t.Parallel()
	f := intelligenceFixture(t, false)
	for _, member := range []string{"alice", "bob"} {
		writeIntelligenceFixture(t, f, "team/members/"+member+"/\x83\x81.txt", "note")
	}
	saveIntelligence(t, f, map[string]any{"person_id": "alice", "model_mapping": map[string]string{"default": "models/openai/custom.yml"}}, 200)
	saveIntelligence(t, f, map[string]any{"person_id": "alice", "inherit_team_defaults": true}, 200)
}

func TestDecisionCredentialStaysInWorkspaceAndNeverEchoes(t *testing.T) {
	t.Parallel()
	f := intelligenceFixture(t, false)
	options, save := api.Prefix+"/intelligences/decisions/options", api.Prefix+"/intelligences/decisions/credential"
	get := func() bool {
		return expectIntelligence(t, f.Call(t, "GET", options, nil), 200)["credential_present"] == true
	}
	if get() {
		t.Fatal("new workspace reports a credential")
	}
	if answer := expectIntelligence(t, f.Call(t, "POST", save, map[string]string{"value": "  synthetic-decision-value  "}), 200); answer["state"] != "unverified" {
		t.Fatalf("save answer: %v", answer)
	}
	if !get() {
		t.Fatal("saved credential is absent")
	}
	for _, item := range []struct {
		value any
		code  int
	}{{[]string{"synthetic-private"}, 422}, {"", 400}, {"  ", 400}} {
		r := f.Call(t, "POST", save, map[string]any{"value": item.value})
		if r.Status != item.code || strings.Contains(string(r.Body), "synthetic-private") {
			t.Fatalf("invalid credential: %d %s", r.Status, r.Body)
		}
	}
	f.Keys.Set(servertest.Locked)
	r := f.Call(t, "POST", save, map[string]string{"value": "synthetic-private"})
	if r.Status != 400 || r.JSON(t)["code"] != "invalid_decision" || strings.Contains(string(r.Body), "synthetic-private") {
		t.Fatalf("locked credential: %d %s", r.Status, r.Body)
	}
}

func TestIntelligenceProviderCatalogAndOwnerAuthentication(t *testing.T) {
	t.Parallel()
	f := intelligenceFixture(t, true)
	path := api.Prefix + "/intelligences/model-providers"
	r := f.Do(t, f.Request(t, "GET", path, nil))
	if r.Status != 401 {
		t.Fatalf("anonymous provider catalog: %d", r.Status)
	}
	results := expectIntelligence(t, f.Call(t, "GET", path, nil), 200)
	found := false
	for _, item := range results["providers"].([]any) {
		row := item.(map[string]any)
		found = found || row["provider"] == "openai" && row["api_key_env"] == "OPENAI_API_KEY"
	}
	if !found {
		t.Fatalf("OpenAI is absent: %v", results)
	}
	if r := expectIntelligence(t, f.Call(t, "GET", intelligencePath, nil), 400); r["code"] != "project_not_found" {
		t.Fatalf("no project: %v", r)
	}
}

func TestMalformedIntelligenceFormsAreRejectedBeforeComparison(t *testing.T) {
	t.Parallel()
	f := intelligenceFixture(t, false)
	for _, test := range []struct {
		name string
		data any
	}{
		{"person_id", "../../keys"},
		{"agent_environment", map[string]any{"dns": map[string]any{"nameservers": []string{"8.8.8.8x"}}}},
		{"agent_environment", map[string]any{"dns": map[string]any{"nameservers": []string{}}}},
	} {
		r := saveIntelligence(t, f, map[string]any{
			test.name: test.data, "expected_revisions": map[string]string{"intelligences/model_mapping.yml": "stale"},
		}, 422)
		if r["code"] != "validation_error" {
			t.Errorf("%s: %v", test.name, r)
		}
	}
	for _, id := range []string{"", "con", "com1", "a\\b", "/private/keys", "a/b", "../../keys"} {
		expectIntelligence(t, f.Call(t, "GET", intelligencePath+"?person_id="+url.QueryEscape(id), nil), 422)
	}
}

func TestStoredDeclarationsReportTheirFileInTheEditor(t *testing.T) {
	t.Parallel()
	f := intelligenceFixture(t, false)
	writeIntelligenceFixture(t, f, config.AgentEnvironmentPath, "dns: {nameservers: [8.8.8.8x]}\n")
	bad := expectIntelligence(t, f.Call(t, "GET", intelligencePath, nil, "x-guildbotics-language", "ja"), 400)
	if bad["code"] != "invalid_agent_environment" || !strings.Contains(bad["message"].(string), "8.8.8.8x") {
		t.Fatalf("invalid environment: %v", bad)
	}
	writeIntelligenceFixture(t, f, config.AgentEnvironmentPath, "dns: {nameservers: host}\n")
	expectIntelligence(t, f.Call(t, "GET", intelligencePath, nil), 200)
}

func TestIntelligenceEditorPreservesOrderAndRejectsInvalidBrainAssignments(t *testing.T) {
	t.Parallel()
	f := intelligenceFixture(t, false)
	writeIntelligenceFixture(t, f, "intelligences/model_mapping.yml",
		"default: models/openai/default.yml\ntranslation: models/gemini/default.yml\nagain: models/openai/default.yml\n")
	writeIntelligenceFixture(t, f, "intelligences/brain_mapping.yml",
		"translation: {kind: model, model: translation}\nobsolete: unused\nagent: {kind: ai_cli, cli_agent: default}\n")
	before := expectIntelligence(t, f.Call(t, "GET", intelligencePath, nil), 200)
	models, brains := before["models"].([]any), before["brain_mapping"].([]any)
	if len(models) != 2 || models[0].(map[string]any)["provider"] != "openai" || models[1].(map[string]any)["provider"] != "gemini" ||
		len(brains) != 2 || brains[0].(map[string]any)["name"] != "translation" || brains[1].(map[string]any)["name"] != "agent" {
		t.Fatalf("the editor changed order or classified a scalar brain: %v %v", models, brains)
	}
	invalid := saveIntelligence(t, f, map[string]any{"brain_mapping": []any{
		map[string]string{"name": "chat_decision", "engine": "cli", "target": "default"},
	}}, 400)
	if invalid["code"] != "invalid_decision" || !strings.Contains(invalid["message"].(string), "not supported for chat_decision") {
		t.Fatalf("invalid decision: %v", invalid)
	}
	after := expectIntelligence(t, f.Call(t, "GET", intelligencePath, nil), 200)
	if !reflect.DeepEqual(before["revisions"], after["revisions"]) {
		t.Fatal("invalid decision modified the configuration")
	}
	writeIntelligenceFixture(t, f, "intelligences/brain_mapping.yml", "agent: {kind: typo}\n")
	expectIntelligence(t, f.Call(t, "GET", intelligencePath, nil), 422)
}

func TestIntelligenceEnvironmentWritesAreTeamScopedAndOptional(t *testing.T) {
	t.Parallel()
	f := intelligenceFixture(t, false)
	local := filepath.Join(f.Workspace(), ".guildbotics", "local", "cli_agent_filesystem_grants.yml")
	shared := filepath.Join(f.Workspace(), ".guildbotics", "config")
	saveIntelligence(t, f, map[string]any{"model_mapping": map[string]string{"default": "models/openai/default.yml"}}, 200)
	for _, file := range []string{local, filepath.Join(shared, config.AgentEnvironmentPath),
		filepath.Join(shared, "intelligences", "cli_agent_filesystem_grants.yml")} {
		if _, err := os.Stat(file); !os.IsNotExist(err) {
			t.Fatalf("omitted setting created %s: %v", file, err)
		}
	}
	form := map[string]any{
		"agent_environment": map[string]any{"dns": map[string]any{"nameservers": []string{"1.1.1.1"}},
			"network": map[string]any{"mode": "allowlist", "allowed_domains": []string{"registry.npmjs.org"}}},
	}
	saveIntelligence(t, f, form, 200)
	team := expectIntelligence(t, f.Call(t, "GET", intelligencePath, nil), 200)
	member := expectIntelligence(t, f.Call(t, "GET", intelligencePath+"?person_id=alice", nil), 200)
	if !reflect.DeepEqual(team["agent_environment"], member["agent_environment"]) {
		t.Fatal("member environment differs")
	}
	member["agent_environment"] = map[string]any{"dns": map[string]string{"nameservers": "host"}}
	saveIntelligence(t, f, member, 200)
	after := expectIntelligence(t, f.Call(t, "GET", intelligencePath, nil), 200)
	if !reflect.DeepEqual(team["agent_environment"], after["agent_environment"]) {
		t.Fatal("member save overwrote team settings")
	}
}

func TestNativeDefinitionsKeepEmptyEffortAndRejectUnknownSettings(t *testing.T) {
	t.Parallel()
	f := intelligenceFixture(t, false)
	relative := "cli_agents/codex/default.yml"
	writeIntelligenceFixture(t, f, "intelligences/"+relative, "effort: {high: {effort: high}}\nnetwork: {mode: unrestricted}\n")
	find := func() map[string]any {
		t.Helper()
		read := expectIntelligence(t, f.Call(t, "GET", intelligencePath, nil), 200)
		for _, row := range read["cli_agents"].([]any) {
			def := row.(map[string]any)
			if def["path"] == relative {
				return def
			}
		}
		t.Fatal("missing native definition")
		return nil
	}
	original := find()
	if original["network"] != nil || len(original["effort"].(map[string]any)) != 1 {
		t.Fatalf("editor exposed native tool fields: %v", original)
	}
	codex := map[string]any{"path": relative, "name": "codex", "effort": map[string]any{"high": map[string]string{"model": "gpt-strong", "effort": "high"}}}
	r := map[string]any{
		"cli_agent_mapping": map[string]string{"default": relative, "writer": "cli_agents/codex/writer.yml"},
		"cli_agents":        []any{codex, map[string]any{"path": "cli_agents/codex/writer.yml", "name": "codex"}},
	}
	saveIntelligence(t, f, r, 200)
	codex["effort"] = map[string]any{}
	saveIntelligence(t, f, r, 200)
	fresh := find()
	if len(fresh["effort"].(map[string]any)) != 0 || len(fresh["effort_fields"].([]any)) != 2 {
		t.Fatalf("explicit empty effort or inherited fields changed: %v", fresh)
	}
	codex["effort"] = map[string]any{"high": map[string]string{"efort": "high"}}
	rejected := saveIntelligence(t, f, r, 400)
	if rejected["code"] != "invalid_effort_settings" || !strings.Contains(rejected["message"].(string), "efort") {
		t.Fatalf("unknown effort: %v", rejected)
	}
	if after := find(); !reflect.DeepEqual(fresh, after) {
		t.Fatalf("invalid effort changed the saved definition: %v", after)
	}
}
