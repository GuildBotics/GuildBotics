package api_test

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment/choicetest"
	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/ops/toollogin"
	"guildbotics/go/internal/server/servertest"
	"guildbotics/go/internal/vm"
)

// toolPackage is a Python package whose terms leave every tool to the person.
func toolPackage(t *testing.T) string {
	t.Helper()
	return choicetest.Package(t, must(filepath.Abs("../../../../guildbotics")))
}

// seedDiagnosticTool has the person choose the tool under the terms of the
// fixture's package, and log in to it.
func seedDiagnosticTool(t *testing.T, f setupFixture, name string) (*toollogin.Service, toollogin.Tool) {
	t.Helper()
	tool, found := toollogin.Find(name)
	if !found {
		t.Fatal(name)
	}
	record := `{"default":{"key":"synthetic","refresh_token":"synthetic","expires_at":"2100-01-01T00:00:00Z"}}`
	if name == "codex" {
		token := "test." + base64.RawURLEncoding.EncodeToString([]byte(`{"exp":4102444800}`)) + ".synthetic"
		record = `{"tokens":{"access_token":"` + token + `","refresh_token":"synthetic"}}`
	}
	device := config.DeviceKey{MachineRoot: filepath.Dir(f.Data()), Keychain: f.Keys}
	file := filepath.Join(f.Data(), "agent_environment", name, "login.sealed")
	if err := config.SealCredentials(device, file, name+":default:"+tool.Provision.Broker.Format, config.CredentialFiles{tool.Provision.Auth: []byte(record)}); err != nil {
		t.Fatal(err)
	}
	choicetest.Choose(t, f.Data(), f.pkg, name)
	return &toollogin.Service{Data: f.Data(), Package: f.pkg, Keychain: f.Keys}, tool
}

func TestEnvironmentAlertsUseTheToolCardProblemAndOnlyActiveAgentSlots(t *testing.T) {
	f := newSetupFixture(t, servertest.Options{Package: toolPackage(t)})
	f.init(t, nil)
	f.add(t, agentSetup("alice"))
	f.add(t, map[string]any{"person_id": "human", "person_name": "Human", "person_type": "human", "is_active": false})
	inactive := agentSetup("inactive")
	inactive["is_active"] = false
	f.add(t, inactive)
	replaceFixtureFile(t, filepath.Join(f.config(), "team", "members", "human", "member.yml"), "is_active: true\n")
	replaceFixtureFile(t, filepath.Join(f.config(), "intelligences", "brain_mapping.yml"), "default: {kind: ai_cli, cli_agent: default}\n")
	replaceFixtureFile(t, filepath.Join(f.config(), "intelligences", "cli_agent_mapping.yml"), "default: cli_agents/grok/default.yml\n")
	service, tool := seedDiagnosticTool(t, f, "grok")
	for _, lang := range []string{"en", "ja"} {
		for _, failed := range []bool{true, false} {
			if err := service.Outcome(tool, failed); err != nil {
				t.Fatal(err)
			}
			header := []string{"X-GuildBotics-Language", lang}
			env := f.request(t, "GET", "/intelligences/agent-environment", nil, 200, header...).JSON(t)
			card := diagnosticRow(t, env["tools"], "name", "grok")
			expected := []any{map[string]any{"person_id": "alice", "name": "Test", "slot": "default"}}
			if card["credentials_saved"] != true || card["authentication_failed"] != failed || !reflect.DeepEqual(card["members"], expected) {
				t.Fatalf("tool %v", card)
			}
			state := f.request(t, "GET", "/system-alerts", nil, 200, header...).JSON(t)
			count := 0
			for _, raw := range diagnosticRows(t, state["alerts"]) {
				alert := diagnosticFields(t, raw)
				if alert["setting"] == "tool" {
					count++
					if !failed || alert["code"] != "agent_environment_tool_unavailable" || alert["command"] != "grok" ||
						alert["person_id"] != "" || alert["reason"] != card["problem"] || alert["dismissible"] != false ||
						!reflect.DeepEqual(alert["actions"], []any{"setup"}) {
						t.Fatal(alert)
					}
				}
			}
			if failed && (count != 1 || card["problem"] != base.T(lang, "intelligences.agent_environment.tool.authentication_failed_browser", "tool", "Grok Build")) ||
				!failed && (count != 0 || card["problem"] != "") {
				t.Fatalf("card %v alerts %v", card, state)
			}
		}
	}
}

// A device that runs nothing is one alert, and a member's slot that cannot be
// resolved is that member's.
func TestEnvironmentAlertsNameTheDeviceAndTheBlockedSlot(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{NoEnvironmentStandIn: true})
	f.init(t, nil)
	f.add(t, agentSetup("alice"))
	f.add(t, agentSetup("bob"))
	replaceFixtureFile(t, filepath.Join(f.config(), "team", "members", "bob", "intelligences", "brain_mapping.yml"), "review: {kind: unknown}\n")
	alerts := f.result(t, "GET", "/system-alerts", nil, 200)["alerts"]
	device := diagnosticRow(t, alerts, "code", "agent_environment_unavailable")
	if device["setting"] != "runtime" || device["reason"] != servertest.ErrNoRuntime.Error() || device["person_id"] != "" {
		t.Errorf("device alert %v", device)
	}
	slots := 0
	for _, raw := range diagnosticRows(t, alerts) {
		if diagnosticFields(t, raw)["code"] == "agent_environment_slot_blocked" {
			slots++
		}
	}
	slot := diagnosticRow(t, alerts, "code", "agent_environment_slot_blocked")
	if slots != 1 || slot["person_id"] != "bob" || slot["command"] != "review" || slot["setting"] != "declaration" ||
		!strings.Contains(slot["reason"].(string), "Unsupported brain kind") {
		t.Errorf("%d slot alerts, %v", slots, slot)
	}
}

func TestHumanOnlyAndUnresolvedToolSlotsProduceNoToolAlerts(t *testing.T) {
	f := newSetupFixture(t, servertest.Options{})
	f.init(t, nil)
	f.add(t, map[string]any{"person_id": "human", "person_name": "Human", "person_type": "human", "is_active": false})
	replaceFixtureFile(t, filepath.Join(f.config(), "team", "members", "human", "member.yml"), "is_active: true\n")
	replaceFixtureFile(t, filepath.Join(f.config(), "intelligences", "cli_agent_mapping.yml"), "default: cli_agents/grok/default.yml\n")
	mapping := filepath.Join(f.config(), "team", "members", "human", "intelligences", "brain_mapping.yml")
	for _, name := range []string{"default", "absent"} {
		replaceFixtureFile(t, mapping, "default: {kind: ai_cli, cli_agent: "+name+"}\n")
		env := f.result(t, "GET", "/intelligences/agent-environment", nil, 200)
		if len(diagnosticRows(t, env["members"])) != 0 {
			t.Fatal(env)
		}
		for _, raw := range diagnosticRows(t, env["tools"]) {
			if tool := diagnosticFields(t, raw); len(diagnosticRows(t, tool["members"])) != 0 {
				t.Fatal(tool)
			}
		}
		alerts := f.result(t, "GET", "/system-alerts", nil, 200)
		for _, raw := range diagnosticRows(t, alerts["alerts"]) {
			if row := diagnosticFields(t, raw); row["person_id"] == "human" || row["code"] == "agent_environment_tool_unavailable" {
				t.Fatal(row)
			}
		}
	}
}

func TestUsageCheckIsSharedByTheToolCardAndAlerts(t *testing.T) {
	for _, name := range []string{"codex", "grok"} {
		t.Run(name, func(t *testing.T) {
			f := newSetupFixture(t, servertest.Options{Package: toolPackage(t)})
			f.init(t, nil)
			f.API.StartSystemSession()
			t.Cleanup(f.API.FinishSystemSession)
			trace, present := f.API.DiagnosticRecords().SystemTraceID()
			if !present {
				t.Fatal("no system trace")
			}
			service, tool := seedDiagnosticTool(t, f, name)
			var calls atomic.Int32
			service.Prepare = func(context.Context, string, string) (vm.Boot, toollogin.Private, error) {
				return vm.Boot{}, func(_ context.Context, _ vm.Boot, _ vm.Process, files map[string][]byte, _ []string, _ vm.Dialogue) (vm.PrivateSession, error) {
					if calls.Add(1) == 1 {
						return vm.PrivateSession{}, errors.New("provider detail belongs only in diagnostics")
					}
					return vm.PrivateSession{Files: files, Ended: vm.Ended{Reply: []byte(`{"windows":[{"name":"primary","used_percent":12}]}`)}}, nil
				}, nil
			}
			f.API.SetDiagnosticToolService(service)
			t.Cleanup(func() { f.API.Work.Cancel(); f.API.Work.Close(); f.API.Work.Wait() })
			path := "/intelligences/cli-agents/" + name + "/usage"
			card := func(lang string) map[string]any {
				env := f.request(t, "GET", "/intelligences/agent-environment", nil, 200, "X-GuildBotics-Language", lang).JSON(t)
				return diagnosticRow(t, env["tools"], "name", name)
			}
			alerts := func(lang string) []any {
				state := f.request(t, "GET", "/system-alerts", nil, 200, "X-GuildBotics-Language", lang).JSON(t)
				var tools []any
				for _, raw := range diagnosticRows(t, state["alerts"]) {
					if diagnosticFields(t, raw)["setting"] == "tool" {
						tools = append(tools, raw)
					}
				}
				return tools
			}
			if got := card("en"); got["usage_check"] != nil || got["problem"] != "" || len(alerts("en")) != 0 {
				t.Fatal(got)
			}
			for range 2 {
				usage := f.result(t, "GET", path, nil, 200)
				if check := diagnosticFields(t, usage["check"]); check["status"] != "failed" || check["trace_id"] != trace || check["checked_at"] == "" {
					t.Fatal(usage)
				}
			}
			if calls.Load() != 1 || len(alerts("en")) != 0 {
				t.Fatal("unused tool generated an alert or usage probe was repeated")
			}
			f.add(t, agentSetup("alice"))
			replaceFixtureFile(t, filepath.Join(f.config(), "intelligences", "brain_mapping.yml"), "default: {kind: ai_cli, cli_agent: default}\n")
			replaceFixtureFile(t, filepath.Join(f.config(), "intelligences", "cli_agent_mapping.yml"), "default: cli_agents/"+name+"/default.yml\n")
			for _, authFailed := range []bool{false, true} {
				if err := service.Outcome(tool, authFailed); err != nil {
					t.Fatal(err)
				}
				for _, lang := range []string{"en", "ja"} {
					got := card(lang)
					expected := base.T(lang, "app_api.errors.cli_agent_usage_failed", "label", tool.Label)
					if authFailed {
						expected = base.T(lang, "intelligences.agent_environment.tool.authentication_failed_browser", "tool", tool.Label)
					}
					toolAlerts := alerts(lang)
					if got["usage_supported"] != true || got["problem"] != expected || strings.Contains(expected, "provider detail") ||
						len(toolAlerts) != 1 || diagnosticFields(t, toolAlerts[0])["reason"] != expected || diagnosticFields(t, toolAlerts[0])["command"] != name {
						t.Fatal(got, toolAlerts)
					}
				}
			}
			if err := service.Outcome(tool, false); err != nil {
				t.Fatal(err)
			}
			usage := f.result(t, "GET", path+"?refresh=true", nil, 200)
			if diagnosticFields(t, usage["check"])["status"] != "succeeded" || calls.Load() != 2 || card("en")["problem"] != "" || len(alerts("en")) != 0 {
				t.Fatal(usage)
			}
		})
	}
}

func TestUsageProbeOutlivesItsReaderAndDoesNotRestoreLoggedOutUsage(t *testing.T) {
	f := newSetupFixture(t, servertest.Options{Package: toolPackage(t)})
	service, _ := seedDiagnosticTool(t, f, "grok")
	started := make(chan int, 2)
	release := make(chan struct{})
	var calls atomic.Int32
	service.Prepare = func(context.Context, string, string) (vm.Boot, toollogin.Private, error) {
		return vm.Boot{}, func(ctx context.Context, _ vm.Boot, _ vm.Process, files map[string][]byte, _ []string, _ vm.Dialogue) (vm.PrivateSession, error) {
			next := int(calls.Add(1))
			started <- next
			if next == 1 {
				select {
				case <-release:
				case <-ctx.Done():
					return vm.PrivateSession{}, ctx.Err()
				}
				return vm.PrivateSession{Files: files, Ended: vm.Ended{Reply: []byte(`{"account":"same","windows":[{"name":"primary","used_percent":12}]}`)}}, nil
			}
			<-ctx.Done()
			return vm.PrivateSession{}, ctx.Err()
		}, nil
	}
	// Install the fake private microVM before accepting any calls.
	f.API.SetDiagnosticToolService(service)
	t.Cleanup(func() { f.API.Work.Cancel(); f.API.Work.Close(); f.API.Work.Wait() })
	const path = api.Prefix + "/intelligences/cli-agents/grok/usage"
	begin := func() (context.CancelFunc, <-chan error) {
		ctx, cancel := context.WithCancel(t.Context())
		req := f.Request(t, "GET", path+"?refresh=true", nil, "Authorization", "Bearer "+f.Token).WithContext(ctx)
		done := make(chan error, 1)
		go func() {
			response, err := f.Client.Do(req)
			if response != nil {
				_ = response.Body.Close()
			}
			done <- err
		}()
		return cancel, done
	}
	cancel, done := begin()
	if <-started != 1 {
		t.Fatal("probe did not start")
	}
	cancel()
	<-done
	close(release)
	first := f.Call(t, "GET", path, nil)
	if first.Status != http.StatusOK || diagnosticFields(t, first.JSON(t)["usage"])["account"] != "same" ||
		diagnosticFields(t, first.JSON(t)["check"])["trace_id"] != "" || calls.Load() != 1 {
		t.Fatalf("usage %d %s", first.Status, first.Body)
	}
	cancel, done = begin()
	if <-started != 2 {
		t.Fatal("refresh did not start")
	}
	cancel()
	<-done
	if err := os.Remove(filepath.Join(f.Data(), "agent_environment", "grok", "login.sealed")); err != nil {
		t.Fatal(err)
	}
	if loggedOut := f.Call(t, "GET", path, nil).JSON(t); loggedOut["usage"] != nil {
		t.Fatal(loggedOut)
	}
	f.API.Work.Cancel()
	f.API.Work.Close()
	f.API.Work.Wait()
	if loggedOut := f.Call(t, "GET", path, nil).JSON(t); loggedOut["usage"] != nil {
		t.Fatal(loggedOut)
	}
}

func TestUnreadableAlertStatePreservesFileAndShowsCurrentProblems(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{})
	f.init(t, nil)
	f.API.DiagnosticRecords().Record(map[string]any{"kind": "event", "type": "command.failed", "command": "demo", "person_id": "alice", "timestamp": "2026-09-29T10:00:00Z"})
	file := filepath.Join(f.Workspace(), ".guildbotics", "local", "run", "system-alerts.json")
	for _, data := range []string{"{", `{"version":2,"alerts":[],"dismissed":[],"cursor":{"offset":0,"device":0,"inode":0,"anchor":""}}`} {
		replaceFixtureFile(t, file, data)
		state := f.result(t, "GET", "/system-alerts", nil, 200)
		alert := diagnosticRow(t, state["alerts"], "code", "command_failed")
		warning := diagnosticRow(t, state["alerts"], "code", "alert_state_unreadable")
		if alert["dismissible"] != false || warning["dismissible"] != false || !strings.Contains(warning["reason"].(string), file) || string(fileBytes(t, file)) != data {
			t.Fatalf("alerts: %v", state)
		}
		got := f.result(t, "POST", "/system-alerts/dismiss", map[string]any{"alert_id": alert["id"]}, 400)
		if !strings.Contains(got["message"].(string), file) || string(fileBytes(t, file)) != data {
			t.Fatalf("dismissal: %v", got)
		}
	}
}
