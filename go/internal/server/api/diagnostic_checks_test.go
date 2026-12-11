package api_test

import (
	"context"
	"encoding/json/jsontext"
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
	"guildbotics/go/internal/environment/envtest"
	"guildbotics/go/internal/server/servertest"
	"guildbotics/go/internal/wire"
)

func TestVerifyChecksWorkspaceAndRecordsCompletion(t *testing.T) {
	f := newSetupFixture(t, servertest.Options{})
	verify := func() map[string]any {
		return f.result(t, "POST", "/verify", nil, 200)
	}
	check := func(answer map[string]any, code string) map[string]any {
		return diagnosticRow(t, answer["checks"], "code", code)
	}
	missing := verify()
	if check(missing, "config_project_file")["status"] != "error" || check(missing, "team_load")["status"] != "error" {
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
		check(empty, "active_members")["status"] != "error" || len(diagnosticRows(t, empty["active_members"])) != 0 {
		t.Fatalf("verify response %v", empty)
	}
	f.add(t, agentSetup("alice"))
	f.add(t, agentSetup("bob"))
	replaceFixtureFile(t, filepath.Join(f.config(), "intelligences", "model_mapping.yml"), "default: models/openai/model.yml\n")
	replaceFixtureFile(t, filepath.Join(f.config(), "intelligences", "cli_agent_mapping.yml"), "default: cli_agents/codex/default.yml\n")
	answer := verify()
	if !reflect.DeepEqual(answer["active_members"], []any{"alice", "bob"}) {
		t.Fatal(answer["active_members"])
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
	f.Keys.Set(servertest.Locked)
	if check(verify(), "secret_store")["status"] != "error" {
		t.Fatal("locked keychain accepted")
	}
	replaceFixtureFile(t, filepath.Join(f.config(), "team", "members", "alice", "member.yml"), "[")
	fail := verify()
	if check(fail, "team_load")["status"] != "error" || len(diagnosticRows(t, fail["checks"])) != 3 {
		t.Fatal(fail)
	}
}

func TestDiagnosticScenarioTargetsMembersAndRunsReadOnlyProbes(t *testing.T) {
	type called struct{ command, person, cwd string }
	var calls []called
	f := newSetupFixture(t, servertest.Options{Guest: envtest.Guest(func(_ context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
		request, facts := must(envtest.Request(e)), must(envtest.Facts(e))
		if !facts.Access.ReadOnly || !strings.Contains(request.Pipe, "Reply with exactly OK") {
			t.Fatalf("diagnostic probe access %v", facts.Access)
		}
		calls = append(calls, called{request.Name, facts.PersonID, request.Cwd})
		if facts.PersonID == "bob" {
			failure := wire.CommandReplyJsonFailureCliAgentResult{
				"stdout": jsontext.Value(`""`), "stderr": jsontext.Value(`"login required"`), "returncode": jsontext.Value("2"),
			}
			return wire.CommandReplyJson{Failure: &wire.CommandReplyJsonFailure{Type: "CommandError", Message: "failed", CliAgentResult: &failure}}, nil
		}
		return wire.CommandReplyJson{TextOutput: "OK"}, nil
	})})
	scenario := func(query string) map[string]any {
		return f.result(t, "POST", "/diagnostics/scenario"+query, nil, http.StatusOK)
	}
	if missing := scenario(""); diagnosticRow(t, missing["errors"], "code", "config_load")["status"] != "error" {
		t.Fatal(missing)
	}
	f.init(t, nil)
	f.add(t, agentSetup("alice"))
	f.add(t, agentSetup("bob"))
	inactive := agentSetup("carol")
	inactive["is_active"] = false
	f.add(t, inactive)
	f.add(t, map[string]any{"person_id": "human", "person_name": "Human", "person_type": "human", "is_active": false, "roles": []string{"architect"}})
	for path, data := range map[string]string{
		"intelligences/model_mapping.yml":                      "default: models/openai/model.yml\n",
		"intelligences/brain_mapping.yml":                      "agent: {kind: ai_cli, cli_agent: default}\ndefault: {kind: model, model: default}\n",
		"intelligences/cli_agent_mapping.yml":                  "default: cli_agents/codex/default.yml\n",
		"team/members/bob/intelligences/cli_agent_mapping.yml": "default: cli_agents/grok/default.yml\n",
	} {
		replaceFixtureFile(t, filepath.Join(f.config(), path), data)
	}
	recipe := must(environment.LoadRecipe(filepath.Join(must(filepath.Abs("../../../../guildbotics")), "templates")))
	if err := os.MkdirAll(filepath.Join(environment.SnapshotsDir(f.Workspace()), recipe.Name("")), 0o700); err != nil {
		t.Fatal(err)
	}
	seedDiagnosticTool(t, f, "codex")
	seedDiagnosticTool(t, f, "grok")
	answer := scenario("")
	if !reflect.DeepEqual(answer["active_members"], []any{"alice", "bob"}) {
		t.Fatal(answer)
	}
	llm := diagnosticRow(t, answer["checks"], "code", "llm_api_key")
	if llm["person_id"] != "alice" || llm["credential"] != true || !reflect.DeepEqual(llm["context"], map[string]any{"provider": "openai", "env_key": "OPENAI_API_KEY"}) {
		t.Fatal(llm)
	}
	grok := diagnosticRow(t, answer["checks"], "target", "grok")
	if grok["status"] != "error" || !reflect.DeepEqual(grok["context"], map[string]any{"stdout": "", "stderr": "login required", "returncode": float64(2)}) {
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
		diagnosticRow(t, human["checks"], "code", "human_member_reference")["status"] != "ok" || len(calls) != 2 {
		t.Fatal(human)
	}
	if carol := scenario("?person_id=carol"); !reflect.DeepEqual(carol["active_members"], []any{"carol"}) ||
		diagnosticRow(t, carol["warnings"], "code", "member_inactive")["person_id"] != "carol" {
		t.Fatal(carol)
	}
	if missing := scenario("?person_id=missing"); diagnosticRow(t, missing["errors"], "code", "member_not_found")["person_id"] != "missing" {
		t.Fatal(missing)
	}
}

func TestTroubleshootingValidatesBeforeStartingAndLabelsEachTrace(t *testing.T) {
	f := newSetupFixture(t, servertest.Options{Guest: envtest.Guest(func(ctx context.Context, entry environment.Entry) (wire.CommandReplyJson, error) {
		return wire.CommandReplyJson{Failure: &wire.CommandReplyJsonFailure{Command: true, Type: "CommandError", Message: "No model."}}, nil
	})})
	f.init(t, nil)
	f.add(t, agentSetup("alice"))
	replaceFixtureFile(t, filepath.Join(f.config(), "commands", "assistants", "troubleshoot.md"), "---\nbrain: none\nread_only: true\n---\nTroubleshoot.\n")
	recipe := must(environment.LoadRecipe(filepath.Join(must(filepath.Abs("../../../../guildbotics")), "templates")))
	if err := os.MkdirAll(filepath.Join(environment.SnapshotsDir(f.Workspace()), recipe.Name("")), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, request := range []any{
		map[string]any{"conversation_id": "c", "message": ""},
		map[string]any{"conversation_id": "", "message": "Why?"},
		map[string]any{"message": "Why?"},
		map[string]any{"conversation_id": "c", "message": "Why?", "focus": map[string]any{"view": "nope"}},
		map[string]any{"conversation_id": "c", "message": "Why?", "focus": map[string]any{"extra": 1}},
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
	replaceFixtureFile(t, project, "language: en\nservices:\n  ticket_service: {name: branvil}\n")
	if count("branvil_credential") != 0 || count("slack_credential") != 0 {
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
	if got := check(); got["status"] != "error" || got["message"] != base.T("en", "integrations.branvil.api.stopped") {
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
	var gotCommands, gotPeople []string
	f := newSetupFixture(t, servertest.Options{Guest: envtest.Guest(func(_ context.Context, entry environment.Entry) (wire.CommandReplyJson, error) {
		request, facts := must(envtest.Request(entry)), must(envtest.Facts(entry))
		gotCommands = append(gotCommands, request.Name)
		gotPeople = append(gotPeople, facts.PersonID)
		if request.Name == "diagnostics/llm" {
			return wire.CommandReplyJson{Failure: &wire.CommandReplyJsonFailure{Type: "RuntimeError", Message: "safe provider refusal",
				InferenceErrorType: "ProviderError", InferenceCategory: "credit"}}, nil
		}
		return wire.CommandReplyJson{TextOutput: "   "}, nil
	})})
	f.init(t, nil)
	f.add(t, agentSetup("alice"))
	f.add(t, agentSetup("bob"))
	replaceFixtureFile(t, filepath.Join(f.config(), "intelligences", "brain_mapping.yml"), "agent: {kind: ai_cli, cli_agent: default}\ndefault: {kind: model, model: default}\n")
	replaceFixtureFile(t, filepath.Join(f.config(), "intelligences", "cli_agent_mapping.yml"), "default: cli_agents/codex/default.yml\n")
	seedDiagnosticTool(t, f, "codex")
	recipe := must(environment.LoadRecipe(filepath.Join(must(filepath.Abs("../../../../guildbotics")), "templates")))
	if err := os.MkdirAll(filepath.Join(environment.SnapshotsDir(f.Workspace()), recipe.Name("")), 0o700); err != nil {
		t.Fatal(err)
	}
	store := must(config.NewSecretStore(base.NewSharedWrites(filepath.Join(f.Root, "identity"), f.Workspace()), config.WorkspaceScope,
		config.DeviceKey{MachineRoot: filepath.Dir(f.Data()), Keychain: f.Keys}))
	if err := store.Set("OPENAI_API_KEY", "synthetic-llm-key"); err != nil {
		t.Fatal(err)
	}
	for _, provider := range []string{"openai", "unknown"} {
		replaceFixtureFile(t, filepath.Join(f.config(), "intelligences", "model_mapping.yml"), "default: models/"+provider+"/default.yml\n")
		answer := f.result(t, "POST", "/diagnostics/scenario?person_id=alice", nil, 200)
		llm := diagnosticRow(t, answer["errors"], "code", "llm_live_call")
		if llm["person_id"] != "alice" || !strings.Contains(llm["message"].(string), "safe provider refusal") ||
			!reflect.DeepEqual(llm["context"], map[string]any{"provider": provider, "error_type": "ProviderError", "category": "credit"}) {
			t.Fatal(llm)
		}
		cli := diagnosticRow(t, answer["errors"], "code", "cli_agent_brain")
		if !reflect.DeepEqual(cli["context"], map[string]any{"empty_stdout": true, "stderr": ""}) {
			t.Fatal(cli)
		}
	}
	if !slices.Equal(gotCommands, []string{"diagnostics/llm", "diagnostics/cli_agent", "diagnostics/llm", "diagnostics/cli_agent"}) ||
		!slices.Equal(gotPeople, []string{"alice", "alice", "alice", "alice"}) {
		t.Fatalf("probes %v %v", gotCommands, gotPeople)
	}
}

func TestTroubleshootingResultKeepsOnlyRecordedTraceReferences(t *testing.T) {
	f := newSetupFixture(t, servertest.Options{Guest: envtest.Guest(func(context.Context, environment.Entry) (wire.CommandReplyJson, error) {
		return wire.CommandReplyJson{Result: jsontext.Value(`{"message":"Found it.","trace_ids":["recorded","missing",""]}`)}, nil
	})})
	f.init(t, nil)
	f.add(t, agentSetup("alice"))
	replaceFixtureFile(t, filepath.Join(f.config(), "commands", "assistants", "troubleshoot.md"), "---\nbrain: none\nread_only: true\n---\nTroubleshoot.\n")
	recipe := must(environment.LoadRecipe(filepath.Join(must(filepath.Abs("../../../../guildbotics")), "templates")))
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
