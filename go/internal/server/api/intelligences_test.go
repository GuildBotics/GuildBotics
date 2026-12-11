package api_test

import (
	"net/url"
	"os"
	"path/filepath"
	"reflect"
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
		!reflect.DeepEqual(read["filesystem_grants"], map[string]any{"documents": []any{}}) {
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

func TestGrantPreviewAndSavesNeverCreateMissingDirectories(t *testing.T) {
	t.Parallel()
	f := intelligenceFixture(t, false)
	request := func(scope, path string) string {
		return api.Prefix + "/intelligences/grant-evaluation?scope=" + scope + "&path=" + url.QueryEscape(path)
	}
	row := expectIntelligence(t, f.Call(t, "GET", request("document", "safe-new"), nil), 200)
	if row["valid"] != true || row["present"] != false {
		t.Fatalf("missing document preview: %v", row)
	}
	missing := filepath.Join(f.Root, "missing")
	invalid := saveIntelligence(t, f, map[string]any{
		"filesystem_grants": map[string]any{"documents": []any{map[string]string{"path": "safe-new", "access": "read"}}},
		"local_grants":      map[string]any{"paths": []any{map[string]string{"path": missing, "access": "read"}}},
		"model_mapping":     map[string]string{"default": "must-not-save"},
	}, 400)
	if invalid["code"] != "invalid_filesystem_grants" {
		t.Fatalf("rejected save: %v", invalid)
	}
	if _, err := os.Stat(filepath.Join(f.Root, "home", "safe-new")); !os.IsNotExist(err) {
		t.Fatalf("a preview created a directory: %v", err)
	}
	read := expectIntelligence(t, f.Call(t, "GET", intelligencePath, nil), 200)
	if read["model_mapping"].(map[string]any)["default"] != "models/openai/default.yml" {
		t.Fatal("rejected save changed a model assignment")
	}
}

func TestMalformedIntelligenceFormsAreRejectedBeforeComparison(t *testing.T) {
	t.Parallel()
	f := intelligenceFixture(t, false)
	for _, test := range []struct {
		name string
		data any
	}{
		{"person_id", "../../keys"}, {"filesystem_grants", []any{}},
		{"filesystem_grants", map[string]any{"documents": []any{map[string]string{"path": "/etc", "access": "read"}}}},
		{"local_grants", map[string]any{"unknown": true}},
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

func TestStoredDeclarationsAndGrantsReportTheirFileInTheEditor(t *testing.T) {
	t.Parallel()
	f := intelligenceFixture(t, false)
	writeIntelligenceFixture(t, f, config.AgentEnvironmentPath, "dns: {nameservers: [8.8.8.8x]}\n")
	bad := expectIntelligence(t, f.Call(t, "GET", intelligencePath, nil, "x-guildbotics-language", "ja"), 400)
	if bad["code"] != "invalid_agent_environment" || !strings.Contains(bad["message"].(string), "8.8.8.8x") {
		t.Fatalf("invalid environment: %v", bad)
	}
	writeIntelligenceFixture(t, f, config.AgentEnvironmentPath, "dns: {nameservers: host}\n")
	writeIntelligenceFixture(t, f, "intelligences/cli_agent_filesystem_grants.yml", "documents: [{path: /etc, access: read_write}]\n")
	bad = expectIntelligence(t, f.Call(t, "GET", intelligencePath, nil, "x-guildbotics-language", "ja"), 400)
	if bad["code"] != "invalid_filesystem_grants" || !strings.Contains(bad["message"].(string), "cli_agent_filesystem_grants.yml") {
		t.Fatalf("invalid grants: %v", bad)
	}
	saveIntelligence(t, f, map[string]any{"filesystem_grants": map[string]any{"documents": []any{}}}, 200)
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
		"filesystem_grants": map[string]any{"documents": []map[string]string{{"path": "Documents/shared", "access": "read"}}},
		"agent_environment": map[string]any{"dns": map[string]any{"nameservers": []string{"1.1.1.1"}},
			"network": map[string]any{"mode": "allowlist", "allowed_domains": []string{"registry.npmjs.org"}}},
	}
	saveIntelligence(t, f, form, 200)
	team := expectIntelligence(t, f.Call(t, "GET", intelligencePath, nil), 200)
	member := expectIntelligence(t, f.Call(t, "GET", intelligencePath+"?person_id=alice", nil), 200)
	for _, field := range []string{"filesystem_grants", "local_grants", "agent_environment"} {
		if !reflect.DeepEqual(team[field], member[field]) {
			t.Fatalf("member environment differs in %s", field)
		}
	}
	member["filesystem_grants"] = map[string]any{"documents": []any{}}
	member["agent_environment"] = map[string]any{"dns": map[string]string{"nameservers": "host"}}
	saveIntelligence(t, f, member, 200)
	after := expectIntelligence(t, f.Call(t, "GET", intelligencePath, nil), 200)
	if !reflect.DeepEqual(team["filesystem_grants"], after["filesystem_grants"]) ||
		!reflect.DeepEqual(team["agent_environment"], after["agent_environment"]) {
		t.Fatal("member save overwrote team settings")
	}
}

func TestGrantPreviewValidatesSyntaxBeforeWorkspaceAndRegistry(t *testing.T) {
	t.Parallel()
	f := intelligenceFixture(t, true)
	for _, candidate := range []struct{ scope, name string }{{"document", "/private"}, {"local", "/"}, {"deny", "/"}} {
		path := api.Prefix + "/intelligences/grant-evaluation?scope=" + candidate.scope + "&path=" + url.QueryEscape(candidate.name)
		result := expectIntelligence(t, f.Call(t, "GET", path, nil), 200)
		if result["valid"] != false || result["reason"] == "" {
			t.Fatalf("invalid spelling: %v", result)
		}
	}
	path := api.Prefix + "/intelligences/grant-evaluation?scope=document&path=Documents"
	if result := expectIntelligence(t, f.Call(t, "GET", path, nil), 409); result["code"] != "workspace_not_configured" {
		t.Fatalf("missing workspace: %v", result)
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
