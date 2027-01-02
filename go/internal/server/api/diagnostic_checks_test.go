package api_test

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/choicetest"
	"guildbotics/go/internal/environment/envtest"
	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/servertest"
	"guildbotics/go/internal/wire"
)

func TestVerifyChecksWorkspaceAndRecordsCompletion(t *testing.T) {
	f := newSetupFixture(t, servertest.Options{Package: toolPackage(t), NoEnvironmentStandIn: true, Inherited: func(name string) (string, bool) {
		if name == "PATH" {
			return "/fixture/bin", true
		}
		return "", false
	}})
	verify := func() map[string]any {
		t.Helper()
		response := f.request(t, "POST", "/verify", nil, 200)
		decoder := jsontext.NewDecoder(bytes.NewReader(response.Body))
		if token, err := decoder.ReadToken(); err != nil || token.Kind() != '{' {
			t.Fatalf("verify response: %s", response.Body)
		}
		for _, field := range []string{"ok", "config", "active_members", "checks", "warnings", "errors"} {
			if token, err := decoder.ReadToken(); err != nil || token.String() != field {
				t.Fatalf("expected %q in %s", field, response.Body)
			}
			if _, err := decoder.ReadValue(); err != nil {
				t.Fatal(err)
			}
		}
		if token, err := decoder.ReadToken(); err != nil || token.Kind() != '}' {
			t.Fatalf("unexpected verify fields in %s", response.Body)
		}
		answer := response.JSON(t)
		for _, status := range []string{"warning", "error"} {
			expected := []any{}
			for _, raw := range diagnosticRows(t, answer["checks"]) {
				if diagnosticFields(t, raw)["status"] == status {
					expected = append(expected, raw)
				}
			}
			if !reflect.DeepEqual(answer[status+"s"], expected) {
				t.Fatalf("%s checks: %v", status, answer)
			}
		}
		return answer
	}
	check := func(answer map[string]any, code string) map[string]any {
		return diagnosticRow(t, answer["checks"], "code", code)
	}
	verifyText := func(key string, args ...string) string {
		return base.T("en", "app_api.verify."+key, args...)
	}
	missing := verify()
	expectedProject := map[string]any{"code": "config_project_file", "status": "error",
		"message": verifyText("config_project_file.error"), "target": filepath.Join(f.config(), "team", "project.yml"), "context": map[string]any{}}
	if row := check(missing, "config_project_file"); !reflect.DeepEqual(row, expectedProject) {
		t.Fatal(row)
	}
	if team := check(missing, "team_load"); missing["ok"] != false || team["status"] != "error" ||
		team["message"] != base.T("en", "app_api.errors.config_not_found") ||
		!reflect.DeepEqual(team["context"], map[string]any{"error_type": "AppApiError"}) {
		t.Fatal(missing)
	}
	f.init(t, nil)
	empty := verify()
	rows := diagnosticRows(t, empty["checks"])
	for i, code := range []string{"config_project_file", "secret_store", "team_load", "active_members"} {
		if diagnosticFields(t, rows[i])["code"] != code {
			t.Fatalf("checks in order: %v", rows)
		}
	}
	if empty["ok"] != false || !reflect.DeepEqual(empty["config"], f.result(t, "GET", "/config/status", nil, 200)) ||
		check(empty, "config_project_file")["status"] != "ok" || check(empty, "secret_store")["status"] != "ok" ||
		len(diagnosticRows(t, empty["active_members"])) != 0 ||
		diagnosticFields(t, diagnosticRows(t, empty["errors"])[0])["code"] != "active_members" {
		t.Fatalf("verify response %v", empty)
	}
	f.add(t, agentSetup("alice"))
	f.add(t, agentSetup("bob"))
	inactive := agentSetup("carol")
	inactive["is_active"] = false
	f.add(t, inactive)
	replaceFixtureFile(t, filepath.Join(f.config(), "intelligences", "model_mapping.yml"), "default: models/openai/model.yml\n")
	replaceFixtureFile(t, filepath.Join(f.config(), "intelligences", "cli_agent_mapping.yml"), "default: cli_agents/codex/default.yml\n")
	choicetest.Choose(t, f.Data(), f.pkg, "codex")
	answer := verify()
	active := []any{"alice", "bob"}
	expectedActive := map[string]any{"code": "active_members", "status": "ok", "message": verifyText("active_members.ok"),
		"target": "", "context": map[string]any{"active_members": active}}
	if !reflect.DeepEqual(answer["active_members"], active) || !reflect.DeepEqual(check(answer, "active_members"), expectedActive) {
		t.Fatal(answer)
	}
	device := f.result(t, "GET", "/intelligences/agent-environment", nil, 200)
	if env := check(answer, "agent_environment"); env["status"] != "error" || env["message"] == "" || env["message"] != device["problem"] {
		t.Fatal(env, device)
	}
	expectedKey := map[string]any{"code": "llm_api_key", "status": "error", "target": "OPENAI_API_KEY",
		"message": base.T("en", "app_api.verify.key.error", "key", "OPENAI_API_KEY"), "context": map[string]any{"provider": "openai"}}
	if key := check(answer, "llm_api_key"); !reflect.DeepEqual(key, expectedKey) {
		t.Fatalf("key %v", key)
	}
	if tool := check(answer, "cli_agent_environment"); tool["target"] != "codex" || tool["status"] != "error" ||
		tool["message"] != base.T("en", "intelligences.agent_environment.tool.credentials_missing_browser", "tool", "Codex") {
		t.Fatalf("tool %v", tool)
	}
	store := must(config.NewSecretStore(base.NewSharedWrites(filepath.Join(f.Root, "identity"), f.Workspace()), config.WorkspaceScope,
		config.DeviceKey{MachineRoot: filepath.Dir(f.Data()), Keychain: f.Keys}))
	if err := store.Set("OPENAI_API_KEY", "synthetic-llm-key"); err != nil {
		t.Fatal(err)
	}
	answer = verify()
	if check(answer, "llm_api_key")["status"] != "ok" {
		t.Fatal(answer)
	}
	traces := f.result(t, "GET", "/diagnostics/traces?source=diagnostics&command=verify&limit=1", nil, 200)
	trace := diagnosticFields(t, diagnosticRows(t, traces["traces"])[0])
	detail := f.result(t, "GET", "/diagnostics/traces/"+trace["trace_id"].(string), nil, 200)
	event := diagnosticRow(t, detail["records"], "type", "verify.completed")
	if trace["status"] != "success" || event["source"] != "diagnostics" || event["command"] != "verify" ||
		!reflect.DeepEqual(event["payload"], map[string]any{"ok": answer["ok"], "checks": answer["checks"]}) {
		t.Fatalf("trace and verification disagreed: %v", event)
	}
	models := filepath.Join(f.config(), "intelligences")
	replaceFixtureFile(t, filepath.Join(models, "models", "fixture", "default.yml"), "api_key_env: PATH\n")
	replaceFixtureFile(t, filepath.Join(models, "model_mapping.yml"), "default: models/fixture/model.yml\n")
	pathKey := map[string]any{"code": "llm_api_key", "status": "ok", "target": "PATH",
		"message": verifyText("key.ok", "key", "PATH"), "context": map[string]any{"provider": "fixture"}}
	if row := check(verify(), "llm_api_key"); !reflect.DeepEqual(row, pathKey) {
		t.Fatal(row)
	}
	replaceFixtureFile(t, filepath.Join(models, "model_mapping.yml"), "default: models/unknown/whatever.yml\n")
	answer = verify()
	if provider := check(answer, "llm_provider"); provider["status"] != "warning" ||
		!reflect.DeepEqual(provider["context"], map[string]any{"provider": "unknown"}) {
		t.Fatal(provider)
	}
	assertNoDiagnosticRow(t, answer["checks"], "llm_api_key")

	replaceFixtureFile(t, filepath.Join(models, "cli_agent_mapping.yml"), "default: cli_agents/grok/default.yml\n")
	service, grok := seedDiagnosticTool(t, f, "grok")
	if err := service.Outcome(grok, true); err != nil {
		t.Fatal(err)
	}
	answer = verify()
	if tool := check(answer, "cli_agent_environment"); tool["status"] != "ok" || tool["target"] != "grok" || check(answer, "agent_environment")["status"] != "error" {
		t.Fatal(check(answer, "cli_agent_environment"), check(answer, "agent_environment"))
	}
	replaceFixtureFile(t, filepath.Join(models, "cli_agent_mapping.yml"), "default: ghost-cli.yml\n")
	answer = verify()
	assertNoDiagnosticRow(t, answer["checks"], "cli_agent_environment")
	if check(answer, "cli_agent_mapping")["status"] != "warning" || check(answer, "agent_environment")["status"] != "error" {
		t.Fatal(answer)
	}

	f.Keys.Set(servertest.Locked)
	answer = verify()
	if row := check(answer, "secret_store"); answer["ok"] != false || row["status"] != "error" || row["message"] != verifyText("secret_store.error") {
		t.Fatal(answer)
	}
	replaceFixtureFile(t, filepath.Join(f.config(), "team", "members", "alice", "member.yml"), "[broken\n")
	fail := verify()
	if team := check(fail, "team_load"); team["status"] != "error" || team["message"] == "" ||
		!reflect.DeepEqual(team["context"], map[string]any{"error_type": "ValueError"}) {
		t.Fatal(fail)
	}
	var codes []any
	for _, raw := range diagnosticRows(t, fail["checks"]) {
		codes = append(codes, diagnosticFields(t, raw)["code"])
	}
	if !reflect.DeepEqual(codes, []any{"config_project_file", "secret_store", "team_load"}) {
		t.Fatal(fail)
	}
}

func assertNoDiagnosticRow(t *testing.T, rows any, code string) {
	t.Helper()
	for _, raw := range diagnosticRows(t, rows) {
		if diagnosticFields(t, raw)["code"] == code {
			t.Fatalf("unexpected %s check: %v", code, raw)
		}
	}
}

func TestDiagnosticScenarioTargetsMembersAndRunsReadOnlyProbes(t *testing.T) {
	type called struct{ command, person, cwd string }
	var calls []called
	var bobOutcome string
	// What the tool wrote to stdout and stderr before it exited with 2.
	exits := map[string][2]string{
		"exit": {"progress", "login required"}, "exit with a long stdout": {strings.Repeat("あ", 501), ""}, "exit without output": {},
	}
	bounded := strings.Repeat("あ", 500)
	f := newSetupFixture(t, servertest.Options{Package: toolPackage(t), Guest: envtest.Guest(func(_ context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
		request, facts := must(envtest.Request(e)), must(envtest.Facts(e))
		if !facts.Access.ReadOnly || !strings.Contains(request.Pipe, "Reply with exactly OK") {
			t.Fatalf("diagnostic probe access %v", facts.Access)
		}
		if facts.PersonID == "bob" && bobOutcome == "refusal" {
			return wire.CommandReplyJson{}, errors.New("environment has no snapshot")
		}
		calls = append(calls, called{request.Name, facts.PersonID, request.Cwd})
		if facts.PersonID == "bob" && bobOutcome == "empty" {
			return wire.CommandReplyJson{TextOutput: "   "}, nil
		}
		if facts.PersonID == "bob" && bobOutcome == "broker" {
			return wire.CommandReplyJson{Failure: &wire.CommandReplyJsonFailure{Type: "RuntimeError", Message: "member broker failed"}}, nil
		}
		if output, ok := exits[bobOutcome]; ok && facts.PersonID == "bob" {
			failure := wire.CommandReplyJsonFailureCliAgentResult{
				"stdout": must(jsontext.AppendQuote(nil, output[0])), "stderr": must(jsontext.AppendQuote(nil, output[1])), "returncode": jsontext.Value("2"),
			}
			return wire.CommandReplyJson{Failure: &wire.CommandReplyJsonFailure{Type: "CommandError", Message: "failed", CliAgentResult: &failure}}, nil
		}
		return wire.CommandReplyJson{TextOutput: "OK"}, nil
	})})
	scenario := func(query string) map[string]any {
		return f.result(t, "POST", "/diagnostics/scenario"+query, nil, http.StatusOK)
	}
	for lang, prefix := range map[string]string{"en": "Configuration could not be loaded:", "ja": "設定を読み込めませんでした: "} {
		missing := f.request(t, "POST", "/diagnostics/scenario", nil, 200, "X-GuildBotics-Language", lang).JSON(t)
		checks := diagnosticRows(t, missing["checks"])
		row := diagnosticRow(t, checks, "code", "config_load")
		if missing["ok"] != false || len(checks) != 1 || !reflect.DeepEqual(checks, missing["errors"]) ||
			len(diagnosticRows(t, missing["warnings"])) != 0 || len(diagnosticRows(t, missing["active_members"])) != 0 ||
			row["status"] != "error" || row["credential"] != false || !reflect.DeepEqual(row["context"], map[string]any{}) ||
			!strings.HasPrefix(row["message"].(string), prefix) {
			t.Fatal(missing)
		}
	}
	f.init(t, nil)
	f.add(t, agentSetup("alice"))
	f.add(t, agentSetup("bob"))
	inactive := agentSetup("carol")
	inactive["is_active"] = false
	f.add(t, inactive)
	f.add(t, map[string]any{"person_id": "human", "person_name": "Human", "person_type": "human", "is_active": false})
	for path, data := range map[string]string{
		"intelligences/model_mapping.yml":                      "default: models/openai/default.yml\n",
		"intelligences/brain_mapping.yml":                      "agent: {kind: ai_cli, cli_agent: default}\ndefault: {kind: model, model: default}\n",
		"intelligences/cli_agent_mapping.yml":                  "default: cli_agents/codex/default.yml\n",
		"team/members/bob/intelligences/cli_agent_mapping.yml": "default: cli_agents/grok/default.yml\n",
	} {
		replaceFixtureFile(t, filepath.Join(f.config(), path), data)
	}
	seedDiagnosticTool(t, f, "codex")
	seedDiagnosticTool(t, f, "grok")
	recipe := choicetest.Recipe(t, f.Data(), f.pkg)
	snapshot := filepath.Join(environment.SnapshotsDir(f.Workspace()), recipe.Name(""))
	if err := os.MkdirAll(snapshot, 0o700); err != nil {
		t.Fatal(err)
	}
	answer := scenario("")
	if !reflect.DeepEqual(answer["active_members"], []any{"alice", "bob"}) ||
		!reflect.DeepEqual(diagnosticRow(t, answer["checks"], "code", "active_members")["context"], map[string]any{"members": []any{"alice", "bob"}}) {
		t.Fatal(answer)
	}
	llm := diagnosticRow(t, answer["checks"], "code", "llm_api_key")
	if llm["person_id"] != "alice" || llm["credential"] != true || !strings.Contains(llm["message"].(string), "OPENAI_API_KEY is not configured") || !reflect.DeepEqual(llm["context"], map[string]any{"provider": "openai", "env_key": "OPENAI_API_KEY"}) {
		t.Fatal(llm)
	}
	grok := diagnosticRow(t, answer["checks"], "target", "grok")
	if grok["status"] != "ok" {
		t.Fatal(grok)
	}
	if codex := diagnosticRow(t, answer["checks"], "target", "codex"); codex["status"] != "ok" {
		t.Fatal(codex)
	}
	if len(calls) != 2 || calls[0].person != "alice" || calls[1].person != "bob" ||
		slices.ContainsFunc(calls, func(c called) bool { return c.command != "diagnostics/cli_agent" }) {
		t.Fatal(calls)
	}
	for _, call := range calls {
		if _, err := os.Stat(call.cwd); !os.IsNotExist(err) {
			t.Errorf("probe directory retained: %v", err)
		}
	}
	if human := scenario("?person_id=human"); !reflect.DeepEqual(human["active_members"], []any{"human"}) ||
		diagnosticRow(t, human["checks"], "code", "human_member_reference")["status"] != "ok" ||
		len(diagnosticRows(t, human["checks"])) != 2 || human["ok"] != true || len(calls) != 2 {
		t.Fatal(human)
	}
	if carol := scenario("?person_id=carol"); !reflect.DeepEqual(carol["active_members"], []any{"carol"}) ||
		!reflect.DeepEqual(diagnosticRow(t, carol["warnings"], "code", "member_inactive")["context"], map[string]any{"inactive_members": []any{"carol"}}) {
		t.Fatal(carol)
	}
	missing := scenario("?person_id=ghost")
	if checks := diagnosticRows(t, missing["checks"]); missing["ok"] != false || len(checks) != 2 ||
		diagnosticFields(t, checks[0])["code"] != "config_load" ||
		diagnosticFields(t, checks[0])["message"] != "Configuration was loaded." ||
		diagnosticFields(t, checks[1])["person_id"] != "ghost" || diagnosticFields(t, checks[1])["status"] != "error" ||
		diagnosticFields(t, checks[1])["message"] != "Member was not found." {
		t.Fatal(missing)
	}
	traces := f.result(t, "GET", "/diagnostics/traces?person_id=ghost", nil, 200)
	trace := diagnosticFields(t, diagnosticRows(t, traces["traces"])[0])
	detail := f.result(t, "GET", "/diagnostics/traces/"+trace["trace_id"].(string), nil, 200)
	completed := diagnosticRow(t, detail["records"], "type", "diagnostics.completed")
	if diagnosticFields(t, completed["payload"])["scope_person_id"] != "ghost" {
		t.Fatal(completed)
	}

	member := filepath.Join(f.config(), "team", "members", "bob")
	cliMapping := filepath.Join(member, "intelligences", "cli_agent_mapping.yml")
	replaceFixtureFile(t, cliMapping, "default: cli_agents/codex/default.yml\n")
	for _, outcome := range []struct {
		name, message string
		context       map[string]any
	}{
		{"empty", "", map[string]any{"empty_stdout": true, "stderr": ""}},
		{"exit", "stderr: login required", map[string]any{"stdout": "progress", "stderr": "login required", "returncode": float64(2)}},
		{"exit with a long stdout", "stdout: " + bounded, map[string]any{"stdout": bounded, "stderr": "", "returncode": float64(2)}},
		{"exit without output", "No stderr was returned.", map[string]any{"stdout": "", "stderr": "", "returncode": float64(2)}},
		{"broker", "member broker failed", map[string]any{"error_type": "RuntimeError"}},
	} {
		bobOutcome = outcome.name
		target := "codex"
		if outcome.name == "broker" {
			target = "grok"
			replaceFixtureFile(t, cliMapping, "default: cli_agents/grok/default.yml\n")
		}
		row := diagnosticRow(t, scenario("?person_id=bob")["errors"], "code", "cli_agent_brain")
		if row["target"] != target || row["person_id"] != "bob" || !reflect.DeepEqual(row["context"], outcome.context) ||
			!strings.Contains(row["message"].(string), outcome.message) {
			t.Fatal(row)
		}
	}
	bobOutcome = "refusal"
	callsBefore := len(calls)
	row := diagnosticRow(t, scenario("?person_id=bob")["errors"], "code", "cli_agent_brain")
	if len(calls) != callsBefore || row["target"] != "grok" || !strings.Contains(row["message"].(string), "environment has no snapshot") {
		t.Fatal(row, calls)
	}
	refused := f.result(t, "GET", "/diagnostics/traces?person_id=bob&source=diagnostics&limit=1", nil, 200)
	refusedTrace := diagnosticFields(t, diagnosticRows(t, refused["traces"])[0])
	refusedDetail := f.result(t, "GET", "/diagnostics/traces/"+refusedTrace["trace_id"].(string), nil, 200)
	var events []any
	for _, raw := range diagnosticRows(t, refusedDetail["records"]) {
		if record := diagnosticFields(t, raw); record["kind"] == "event" {
			events = append(events, record["type"])
		}
	}
	if !reflect.DeepEqual(events, []any{"diagnostics.completed"}) || refusedTrace["status"] != "success" ||
		refusedTrace["command"] != "diagnostics" || diagnosticFields(t, refusedTrace["attributes"])["run.entry"] == "command" {
		t.Fatal(refusedTrace, events)
	}
	probe := filepath.Join(member, "commands", "diagnostics", "cli_agent.md")
	replaceFixtureFile(t, probe, "---\nbrain: agent\nread_only: false\n---\nProbe")
	row = diagnosticRow(t, scenario("?person_id=bob")["errors"], "code", "cli_agent_brain")
	if !strings.Contains(row["message"].(string), "read-only") {
		t.Error(row)
	}
	if err := os.Remove(probe); err != nil {
		t.Fatal(err)
	}
	brain := filepath.Join(member, "intelligences", "brain_mapping.yml")
	for _, example := range []struct {
		mapping, message string
		context          map[string]any
	}{
		{"agent: {kind: model, model: default}\n", "", map[string]any{"brain": "agent"}},
		{"agent: {kind: foo}\n", "Unsupported brain kind", map[string]any{"error_type": "ValueError"}},
	} {
		replaceFixtureFile(t, brain, example.mapping)
		row := diagnosticRow(t, scenario("?person_id=bob")["errors"], "code", "cli_agent_brain")
		if !reflect.DeepEqual(row["context"], example.context) || !strings.Contains(row["message"].(string), example.message) {
			t.Fatal(row)
		}
	}
	replaceFixtureFile(t, filepath.Join(member, "commands", "diagnostics", "cli_agent.py"), "COMMAND_METADATA = dynamic()\n")
	row = diagnosticRow(t, scenario("?person_id=bob")["errors"], "code", "cli_agent_brain")
	if !reflect.DeepEqual(row["context"], map[string]any{"error_type": "ValueError"}) {
		t.Fatal(row)
	}

	for _, person := range []string{"alice", "bob", "human"} {
		replaceFixtureFile(t, filepath.Join(f.config(), "team", "members", person, "member.yml"), fmt.Sprintf("is_active: %t\n", person == "human"))
	}
	none := scenario("")
	if checks := diagnosticRows(t, none["checks"]); none["ok"] != false || len(checks) != 2 ||
		len(diagnosticRows(t, none["active_members"])) != 0 || diagnosticFields(t, checks[1])["code"] != "active_members" ||
		diagnosticFields(t, checks[1])["message"] != "No active members are configured." {
		t.Fatal(none)
	}
}

func TestDiagnosticScenarioKeepsChecksWhenCredentialsCannotBeRead(t *testing.T) {
	f := newSetupFixture(t, servertest.Options{Guest: envtest.Guest(func(context.Context, environment.Entry) (wire.CommandReplyJson, error) {
		t.Fatal("the guest ran while the host credential store was locked")
		return wire.CommandReplyJson{}, nil
	})})
	f.init(t, nil)
	f.add(t, agentSetup("alice"))
	for path, data := range map[string]string{
		"team/project.yml":                    "language: en\nservices:\n  chat_service: {name: slack}\n",
		"team/members/alice/member.yml":       "is_active: true\nmessage_channels:\n  - name: general\n    chat: {channel_id: C000000001}\n",
		"intelligences/model_mapping.yml":     "default: models/openai/default.yml\n",
		"intelligences/cli_agent_mapping.yml": "default: cli_agents/codex/default.yml\n",
		"intelligences/brain_mapping.yml":     "agent: {kind: ai_cli, cli_agent: default}\ndefault: {kind: model, model: default}\n",
	} {
		replaceFixtureFile(t, filepath.Join(f.config(), path), data)
	}
	device := config.DeviceKey{MachineRoot: filepath.Dir(f.Data()), Keychain: f.Keys}
	store := must(config.NewSecretStore(base.NewSharedWrites(filepath.Join(f.Root, "identity"), f.Workspace()), config.IdentityScope, device))
	if err := store.Set("ALICE_SLACK_BOT_TOKEN", "synthetic-token"); err != nil {
		t.Fatal(err)
	}
	choicetest.Choose(t, f.Data(), f.pkg, "codex")
	f.Keys.Set(servertest.Locked)
	answer := f.result(t, "POST", "/diagnostics/scenario?person_id=alice", nil, 200)
	if answer["ok"] != false || !reflect.DeepEqual(answer["active_members"], []any{"alice"}) {
		t.Fatal(answer)
	}
	for _, expected := range []struct{ code, status, person string }{
		{"config_load", "ok", ""}, {"llm_api_key", "error", "alice"},
		{"cli_agent_brain", "error", "alice"}, {"slack_app_token", "error", "alice"},
	} {
		row := diagnosticRow(t, answer["checks"], "code", expected.code)
		if row["status"] != expected.status || row["person_id"] != expected.person {
			t.Fatal(row)
		}
	}
	cli := diagnosticRow(t, answer["checks"], "code", "cli_agent_brain")
	if cli["target"] != "codex" || !strings.Contains(cli["message"].(string), "The host secret store is unavailable.") {
		t.Fatal(cli)
	}
	if key := diagnosticRow(t, answer["checks"], "code", "llm_api_key"); key["credential"] != true ||
		!reflect.DeepEqual(key["context"], map[string]any{"provider": "openai", "env_key": "OPENAI_API_KEY"}) {
		t.Fatal(key)
	}
}

// A check whose reader went away ends its trace as cancelled, and nobody is
// asked to look at it.
func TestACancelledScenarioIsNotCompletedAndRaisesNoAlert(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	f := newSetupFixture(t, servertest.Options{Package: toolPackage(t), Guest: envtest.Guest(func(ctx context.Context, _ environment.Entry) (wire.CommandReplyJson, error) {
		close(started)
		<-ctx.Done()
		return wire.CommandReplyJson{}, ctx.Err()
	})})
	f.init(t, nil)
	f.add(t, agentSetup("alice"))
	replaceFixtureFile(t, filepath.Join(f.config(), "intelligences", "model_mapping.yml"), "default: models/openai/default.yml\n")
	replaceFixtureFile(t, filepath.Join(f.config(), "intelligences", "brain_mapping.yml"),
		"agent: {kind: ai_cli, cli_agent: default}\ndefault: {kind: model, model: default}\n")
	replaceFixtureFile(t, filepath.Join(f.config(), "intelligences", "cli_agent_mapping.yml"), "default: cli_agents/codex/default.yml\n")
	seedDiagnosticTool(t, f, "codex")
	recipe := choicetest.Recipe(t, f.Data(), f.pkg)
	if err := os.MkdirAll(filepath.Join(environment.SnapshotsDir(f.Workspace()), recipe.Name("")), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		<-started
		cancel()
	}()
	request := f.Request(t, "POST", api.Prefix+"/diagnostics/scenario", nil, "Authorization", "Bearer "+f.Token)
	if response, err := f.Client.Do(request.WithContext(ctx)); err == nil {
		response.Body.Close()
		t.Fatalf("answered %d before the reader went away", response.StatusCode)
	}
	var trace map[string]any
	eventually(t, "the cancelled check never ended", func() bool {
		if traces := diagnosticRows(t, f.result(t, "GET", "/diagnostics/traces?source=diagnostics", nil, 200)["traces"]); len(traces) == 1 {
			trace = diagnosticFields(t, traces[0])
		}
		return trace["status"] == "failed"
	})
	records := f.result(t, "GET", "/diagnostics/traces/"+trace["trace_id"].(string), nil, 200)["records"]
	if failed := diagnosticRow(t, records, "type", "command.failed"); diagnosticFields(t, failed["payload"])["error_type"] != "CancelledError" {
		t.Error(failed)
	}
	for _, raw := range diagnosticRows(t, f.result(t, "GET", "/system-alerts", nil, 200)["alerts"]) {
		if alert := diagnosticFields(t, raw); alert["code"] == "command_failed" {
			t.Errorf("alert %v", alert)
		}
	}
}

func TestTroubleshootingValidatesBeforeStartingAndLabelsEachTrace(t *testing.T) {
	f := newSetupFixture(t, servertest.Options{Guest: envtest.Guest(func(ctx context.Context, entry environment.Entry) (wire.CommandReplyJson, error) {
		return wire.CommandReplyJson{Failure: &wire.CommandReplyJsonFailure{Command: true, Type: "CommandError", Message: "No model."}}, nil
	})})
	f.init(t, nil)
	f.add(t, agentSetup("alice"))
	replaceFixtureFile(t, filepath.Join(f.config(), "commands", "assistants", "troubleshoot.md"), "---\nbrain: none\nread_only: true\n---\nTroubleshoot.\n")
	recipe := must(environment.LoadRecipe(filepath.Join(must(filepath.Abs("../../../../guildbotics")), "templates"), nil))
	if err := os.MkdirAll(filepath.Join(environment.SnapshotsDir(f.Workspace()), recipe.Name("")), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, request := range []any{
		map[string]any{"conversation_id": "c", "message": ""},
		map[string]any{"conversation_id": "", "message": "Why?"},
		map[string]any{"message": "Why?"},
		map[string]any{"conversation_id": "c", "message": "Why?", "focus": map[string]any{"view": "nope"}},
		map[string]any{"conversation_id": "c", "message": "Why?", "focus": map[string]any{"extra": 1}},
		map[string]any{"conversation_id": "c", "message": "Why?", "unexpected": 1},
		map[string]any{"conversation_id": strings.Repeat("x", 129), "message": "Why?"},
	} {
		wantConfigCode(t, f.result(t, "POST", "/diagnostics/troubleshoot", request, 422), "validation_error")
	}
	for _, query := range []struct {
		focus any
		label string
	}{{nil, "trace"}, {map[string]any{"view": "trace", "trace_id": "abc123"}, "abc123"}} {
		answer := f.result(t, "POST", "/diagnostics/troubleshoot", map[string]any{
			"conversation_id": "conv-1", "message": "Why?", "person": "alice", "focus": query.focus,
		}, 502)
		wantConfigCode(t, answer, "troubleshooting_failed")
		id := diagnosticFields(t, answer["context"])["trace_id"].(string)
		detail := f.result(t, "GET", "/diagnostics/traces/"+id, nil, 200)
		summary := diagnosticFields(t, detail["summary"])
		if summary["command"] != "troubleshoot:"+query.label || summary["person_id"] != "alice" ||
			diagnosticFields(t, summary["attributes"])["troubleshooting.conversation_id"] != "conv-1" {
			t.Fatal(summary)
		}
	}
}

func TestDiagnosticDeviceHealthReadsRecordedTurnsAndDismissesOnlyTheAlert(t *testing.T) {
	f := newSetupFixture(t, servertest.Options{})
	f.init(t, nil)
	configBefore := configBytes(t, f.config())
	store := f.API.DiagnosticRecords()
	for _, kind := range []string{"span.finished", "span.failed", "command.failed"} {
		traceID := "trace-1"
		if kind == "command.failed" {
			traceID = "trace-2"
		}
		store.Record(map[string]any{"kind": "event", "type": kind, "trace_id": traceID, "timestamp": "2026-09-29T10:00:00Z",
			"person_id": "alice", "command": "workflows/demo", "attributes": map[string]any{"agent.kind": "cli_agent", "agent.adapter": "codex",
				"credential.provider": "llm", "llm.provider": "openai", "error.category": "credit", "error.status_code": 429, "error.response": "credit answer"},
			"payload": map[string]any{"model": "actual", "model_specified": true, "effort": "xhigh"}})
	}
	want := `[{"agent":"codex","effort":"xhigh","model":"actual","model_specified":true,"person_id":"alice","timestamp":"2026-09-29T10:00:00Z"}]`
	if got := string(f.request(t, "GET", "/intelligences/cli-agents/last-turns", nil, 200).Body); got != want {
		t.Fatalf("last turns %s", got)
	}
	want = `{"jev":null,"llm":{"openai":{"category":"credit","response":"credit answer","status_code":429,"timestamp":"2026-09-29T10:00:00Z"}}}`
	if got := string(f.request(t, "GET", "/intelligences/inference-failures", nil, 200).Body); got != want {
		t.Fatalf("inference %s", got)
	}
	alerts := f.result(t, "GET", "/system-alerts", nil, 200)
	alert := diagnosticRow(t, alerts["alerts"], "code", "command_failed")
	dismiss := f.result(t, "POST", "/system-alerts/dismiss", map[string]any{"alert_id": alert["id"]}, 200)
	for _, raw := range diagnosticRows(t, dismiss["alerts"]) {
		if diagnosticFields(t, raw)["id"] == alert["id"] {
			t.Fatal("dismissed alert remains")
		}
	}
	for _, bad := range []any{map[string]any{}, map[string]any{"alert_id": ""}, map[string]any{"alert_id": 17}, []any{}} {
		wantConfigCode(t, f.result(t, "POST", "/system-alerts/dismiss", bad, 422), "validation_error")
	}
	unknown := f.result(t, "POST", "/system-alerts/dismiss", map[string]any{"alert_id": "unknown"}, 200)
	if !reflect.DeepEqual(dismiss, unknown) || !reflect.DeepEqual(configBefore, configBytes(t, f.config())) {
		t.Fatal("dismissal changed another alert or shared configuration", dismiss, unknown)
	}
	original := f.result(t, "GET", "/diagnostics/traces/trace-2", nil, 200)
	diagnosticRow(t, original["records"], "type", "command.failed")
}

func TestVerifyChecksOnlyConfiguredProvidersAndReportsUnreadableMemberCredentials(t *testing.T) {
	f := newSetupFixture(t, servertest.Options{})
	f.init(t, nil)
	f.add(t, agentSetup("alice"))
	f.add(t, map[string]any{"person_id": "owner", "person_name": "Owner", "person_type": "human", "is_active": false})
	replaceFixtureFile(t, filepath.Join(f.config(), "team", "members", "alice", "member.yml"), "is_active: true\nmessage_channels:\n  - name: general\n    chat: {channel_id: C1}\n")
	replaceFixtureFile(t, filepath.Join(f.config(), "team", "members", "owner", "member.yml"), "is_active: true\nmessage_channels:\n  - name: general\n    chat: {channel_id: C1}\n")
	project := filepath.Join(f.config(), "team", "project.yml")
	count := func(code string) int {
		answer := f.result(t, "POST", "/verify", nil, 200)
		rows := diagnosticRows(t, answer["checks"])
		n := 0
		for _, raw := range rows {
			row := diagnosticFields(t, raw)
			if row["code"] == code {
				n++
				if code == "slack_credential" && diagnosticFields(t, row["context"])["person_id"] != "alice" {
					t.Fatal(row)
				}
			}
		}
		return n
	}
	if count("provider_secret") != 0 || count("branvil_credential") != 0 || count("slack_credential") != 0 {
		t.Fatal("unconfigured providers were checked")
	}
	replaceFixtureFile(t, project, "language: en\nservices:\n  ticket_service: {name: branvil}\n")
	if count("provider_secret") != 0 || count("branvil_credential") != 0 || count("slack_credential") != 0 {
		t.Fatal("Branvil required a member credential")
	}
	replaceFixtureFile(t, project, "language: en\nservices:\n  ticket_service: {name: branvil}\n  chat_service: {name: slack}\n")
	if count("slack_credential") != 2 {
		t.Fatal("Slack did not check both agent credentials")
	}
	identity := filepath.Join(f.Root, "identity")
	store := must(config.NewSecretStore(base.NewSharedWrites(identity, f.Workspace()), config.IdentityScope,
		config.DeviceKey{MachineRoot: filepath.Dir(f.Data()), Keychain: f.Keys}))
	if err := store.Set("OPENAI_API_KEY", "synthetic-llm-key"); err != nil {
		t.Fatal(err)
	}
	replaceFixtureFile(t, filepath.Join(identity, ".guildbotics", "local", "secrets.enc.json"), `{"version":1}`)
	answer := f.result(t, "POST", "/verify", nil, 200)
	if diagnosticRow(t, answer["checks"], "code", "secret_store")["status"] != "ok" {
		t.Fatal(answer)
	}
	want := map[string]any{"code": "member_credentials", "status": "error", "target": "",
		"message": "The settings of alice could not be read, so its credentials were not checked.", "context": map[string]any{"person_id": "alice"}}
	for _, rows := range []any{answer["checks"], answer["errors"]} {
		var members []any
		for _, raw := range diagnosticRows(t, rows) {
			row := diagnosticFields(t, raw)
			if row["code"] == "member_credentials" && diagnosticFields(t, row["context"])["person_id"] == "alice" {
				members = append(members, row)
			}
		}
		if !reflect.DeepEqual(members, []any{want}) {
			t.Fatal(members)
		}
	}
	if count("member_credentials") != 2 || count("slack_credential") != 0 {
		t.Fatal("failed to explain each member's unreadable credentials once")
	}
}

func TestBranvilScenarioChecksTheSelectedExecutionRegistration(t *testing.T) {
	f := newSetupFixture(t, servertest.Options{})
	f.init(t, nil)
	f.add(t, map[string]any{"person_id": "owner", "person_name": "Owner", "person_type": "human", "is_active": false})
	replaceFixtureFile(t, filepath.Join(f.config(), "team", "project.yml"), "language: en\nservices:\n  ticket_service: {name: branvil}\n")
	path := "/diagnostics/scenario?person_id=owner"
	check := func() map[string]any {
		return diagnosticRow(t, f.result(t, "POST", path, nil, 200)["checks"], "code", "branvil_workspace")
	}
	const stopped = "integrations.branvil.api.stopped"
	if got := check(); got["status"] != "error" || got["message"] == stopped || got["message"] != base.T("en", stopped) {
		t.Fatal(got)
	}
	world := branviltest.NewWorld(t, nil)
	f.API.AttachCodeHost(schedulerBranvil{world.Service})
	if got := check(); got["status"] != "error" || got["target"] != "" {
		t.Fatal(got)
	}
	if err := world.Service.App.RegisterExecutionRoot(f.Workspace(), "acme"); err != nil {
		t.Fatal(err)
	}
	if got := check(); got["status"] != "ok" || got["target"] != "acme" {
		t.Fatal(got)
	}
}

func TestDiagnosticLLMReportsSafeFailureTypeForKnownAndUnknownProviders(t *testing.T) {
	var commands, people []string
	var failure *wire.CommandReplyJsonFailure
	f := newSetupFixture(t, servertest.Options{Package: toolPackage(t), Guest: envtest.Guest(func(_ context.Context, entry environment.Entry) (wire.CommandReplyJson, error) {
		request, facts := must(envtest.Request(entry)), must(envtest.Facts(entry))
		commands = append(commands, request.Name)
		people = append(people, facts.PersonID)
		if request.Name == "diagnostics/llm" && failure != nil {
			return wire.CommandReplyJson{Failure: failure}, nil
		}
		return wire.CommandReplyJson{TextOutput: "OK"}, nil
	})})
	f.init(t, nil)
	f.add(t, agentSetup("alice"))
	f.add(t, agentSetup("bob"))
	replaceFixtureFile(t, filepath.Join(f.config(), "intelligences", "brain_mapping.yml"), "agent: {kind: ai_cli, cli_agent: default}\ndefault: {kind: model, model: default}\n")
	replaceFixtureFile(t, filepath.Join(f.config(), "intelligences", "cli_agent_mapping.yml"), "default: cli_agents/codex/default.yml\n")
	seedDiagnosticTool(t, f, "codex")
	recipe := choicetest.Recipe(t, f.Data(), f.pkg)
	if err := os.MkdirAll(filepath.Join(environment.SnapshotsDir(f.Workspace()), recipe.Name("")), 0o700); err != nil {
		t.Fatal(err)
	}
	store := must(config.NewSecretStore(base.NewSharedWrites(filepath.Join(f.Root, "identity"), f.Workspace()), config.WorkspaceScope,
		config.DeviceKey{MachineRoot: filepath.Dir(f.Data()), Keychain: f.Keys}))
	if err := store.Set("OPENAI_API_KEY", "synthetic-llm-key"); err != nil {
		t.Fatal(err)
	}
	for _, example := range []struct {
		mapping, person string
		failure         *wire.CommandReplyJsonFailure
		context         map[string]any
	}{
		{"models/openai/default.yml", "bob", nil, map[string]any{"provider": "openai"}},
		{"models/openai/default.yml", "bob",
			&wire.CommandReplyJsonFailure{Type: "CommandError", Message: "provider refused",
				InferenceErrorType: "HTTPStatusError", InferenceCategory: "credit"},
			map[string]any{"provider": "openai", "error_type": "HTTPStatusError", "category": "credit"}},
		{"unclassified", "alice", nil, map[string]any{"provider": ""}},
		{"models/openai/default.yml", "alice",
			&wire.CommandReplyJsonFailure{Type: "RuntimeError", Message: "invalid api key"},
			map[string]any{"provider": "openai", "error_type": "RuntimeError"}},
	} {
		failure = example.failure
		commands, people = nil, nil
		replaceFixtureFile(t, filepath.Join(f.config(), "intelligences", "model_mapping.yml"), "default: "+example.mapping+"\n")
		answer := f.result(t, "POST", "/diagnostics/scenario?person_id="+example.person, nil, 200)
		assertNoDiagnosticRow(t, answer["checks"], "llm_api_key")
		llm := diagnosticRow(t, answer["checks"], "code", "llm_live_call")
		status := "ok"
		if failure != nil {
			status = "error"
			if message := llm["message"].(string); !strings.HasPrefix(message, "LLM live check failed: ") || !strings.Contains(message, failure.Message) {
				t.Fatal(llm)
			}
		}
		if llm["person_id"] != example.person || llm["status"] != status || !reflect.DeepEqual(llm["context"], example.context) ||
			answer["ok"] != (failure == nil) || !reflect.DeepEqual(answer["active_members"], []any{example.person}) ||
			!slices.Equal(commands, []string{"diagnostics/llm", "diagnostics/cli_agent"}) ||
			!slices.Equal(people, []string{example.person, example.person}) {
			t.Fatal(answer, commands, people)
		}
	}
}

func TestTroubleshootingResultKeepsOnlyRecordedTraceReferences(t *testing.T) {
	f := newSetupFixture(t, servertest.Options{Guest: envtest.Guest(func(_ context.Context, entry environment.Entry) (wire.CommandReplyJson, error) {
		access := must(envtest.Facts(entry)).Access
		slices.Sort(access.Inspects)
		if want := []wire.CommandAccessInspectsElem{"config", "diagnostics"}; !access.ReadOnly || !slices.Equal(access.Inspects, want) {
			t.Errorf("the assistant's access %+v", access)
		}
		return wire.CommandReplyJson{Result: jsontext.Value(`{"message":"Found it.","trace_ids":["recorded","missing",""]}`)}, nil
	})})
	f.init(t, nil)
	f.add(t, agentSetup("alice"))
	replaceFixtureFile(t, filepath.Join(f.config(), "intelligences", "cli_agent_mapping.yml"), "default: cli_agents/codex/default.yml\n")
	choicetest.Choose(t, f.Data(), f.pkg, "codex")
	recipe := choicetest.Recipe(t, f.Data(), f.pkg)
	if err := os.MkdirAll(filepath.Join(environment.SnapshotsDir(f.Workspace()), recipe.Name("")), 0o700); err != nil {
		t.Fatal(err)
	}
	f.API.DiagnosticRecords().Record(map[string]any{"kind": "event", "type": "command.finished", "trace_id": "recorded",
		"timestamp": "2026-11-01T12:00:00Z", "person_id": "alice", "source": "manual", "command": "demo", "payload": map[string]any{}, "attributes": map[string]any{}})
	result := f.result(t, "POST", "/diagnostics/troubleshoot", map[string]any{"conversation_id": "conv-1", "message": "Why?", "person": "alice"}, 200)
	if result["message"] != "Found it." || !reflect.DeepEqual(result["trace_ids"], []any{"recorded"}) || result["trace_id"] == "" {
		t.Fatal(result)
	}
}
