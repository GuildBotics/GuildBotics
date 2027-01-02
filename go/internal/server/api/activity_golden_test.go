package api

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/observability"
)

func goldenRecord(t *testing.T, name string) any {
	t.Helper()
	bytes, err := os.ReadFile(filepath.Join("../../../../records/golden", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	value, err := base.ParseJSON(bytes)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func sameGoldenRecord(t *testing.T, got, want any) {
	t.Helper()
	if actual, expected := diagnosticJSON(got), diagnosticJSON(want); actual != expected {
		t.Errorf("got %s, want %s", actual, expected)
	}
}

func TestFrozenActivityLifecycles(t *testing.T) {
	cases := diagnosticArray(goldenRecord(t, "activity-lifecycles"))
	if len(cases) != 5 {
		t.Fatalf("lifecycle cases = %d", len(cases))
	}
	for _, raw := range cases {
		row := jsonObject(raw)
		t.Run(jsonTextField(row, "test"), func(t *testing.T) {
			record := jsonObject(row["arguments"])["record"]
			var got any
			if row["function"] == "lifecycle_from_run" {
				run, err := observability.ParseRunRecord([]byte(diagnosticJSON(record)))
				if err != nil {
					t.Fatal(err)
				}
				got = observability.LifecycleFromRun(run)
			} else {
				got = observability.LifecycleFromSession(record)
			}
			sameGoldenRecord(t, got, row["expected"])
		})
	}
}

func TestFrozenTimelineSessions(t *testing.T) {
	cases := diagnosticArray(goldenRecord(t, "timeline-sessions"))
	if len(cases) != 56 {
		t.Fatalf("session cases = %d", len(cases))
	}
	for _, raw := range cases {
		row := jsonObject(raw)
		t.Run(jsonTextField(row, "test"), func(t *testing.T) {
			got := observability.Sessions(diagnosticArray(row["members"]), diagnosticArray(row["lifecycles"]), diagnosticArray(row["records"]),
				func(id string) bool { return slices.Contains(diagnosticArray(row["details"]), any(id)) },
				func(key string, pairs [][2]string) string {
					params := []string{}
					for _, pair := range pairs {
						params = append(params, pair[:]...)
					}
					return base.T(jsonTextField(row, "language"), key, params...)
				}, memoryActivityLink)
			sameGoldenRecord(t, got, row["expected"])
		})
	}
}

func TestFrozenPresentationBranches(t *testing.T) {
	const assistant = "diagnostics.executions.agentRuntime."
	for _, c := range []struct {
		kind, event string
		payload     map[string]any
		want        map[string]any
	}{
		{"event", "agent_runtime.assistant", map[string]any{"name": "partial", "message": "Hello", "partial": true},
			map[string]any{"label_key": assistant + "assistant_partial", "message": "Hello"}},
		{"event", "agent_runtime.assistant", map[string]any{"name": "thinking", "message": "Reply"},
			map[string]any{"label_key": assistant + "assistant_thinking", "message": "Reply"}},
		{"event", "agent_runtime.assistant", map[string]any{"name": "completed", "message": "Reply"},
			map[string]any{"label_key": assistant + "assistant", "message": "Reply"}},
		{"event", "span.finished", map[string]any{"model": "claude-sonnet-5", "duration_ms": uint64(24100), "effort": "high"},
			map[string]any{"message": "claude-sonnet-5 · high · 24.1s"}},
		{"io", "llm.request", map[string]any{"effort": map[string]any{"requested": "HIGH", "resolved": "high"}}, map[string]any{"effort": "high"}},
		{"io", "llm.request", map[string]any{}, map[string]any{"effort": ""}},
		{"io", "cli_agent.request", map[string]any{"effort": map[string]any{"requested": "high", "resolved": ""}}, map[string]any{"effort": ""}},
		{"event", "command.finished", map[string]any{"effort": map[string]any{"resolved": "high"}}, map[string]any{"effort": ""}},
		{"event", "command.deferred", map[string]any{"message": "Service unavailable."},
			map[string]any{"label_key": diagnosticLabels + "command_deferred", "message": "Service unavailable.", "tone": "info"}},
		{"event", "gateway.route_refused", map[string]any{"method": "POST", "path": "/not-allowed"},
			map[string]any{"label_key": diagnosticLabels + "gateway_route_refused", "message": "POST /not-allowed", "tone": "info"}},
		{"event", "agent_environment.network_egress_candidate", map[string]any{"candidates": []any{
			map[string]any{"destination": "blocked.example", "port": uint64(443)}, map[string]any{"destination": "203.0.113.8"},
		}}, map[string]any{"label_key": diagnosticLabels + "network_egress_candidate", "message": "blocked.example:443, 203.0.113.8", "tone": "info"}},
	} {
		t.Run(c.event, func(t *testing.T) {
			record := map[string]any{"kind": c.kind, "type": c.event, "payload": c.payload}
			value, err := base.ParseJSON([]byte(diagnosticJSON(presentRecord(record, time.UTC))))
			if err != nil {
				t.Fatal(err)
			}
			for field, want := range c.want {
				sameGoldenRecord(t, jsonObject(value)[field], want)
			}
		})
	}
}

func TestRateLimitPresentationLocalizesTheResetTime(t *testing.T) {
	local := time.FixedZone("fixture", 9*60*60)
	for _, c := range []struct{ at, hint, suffix, display string }{
		{"2026-10-03T15:30:12+09:00", "Resets in 25h57m34s", "_with_reset", "2026-10-03 15:30:12+09:00"},
		{"2026-10-03T06:30:12Z", "", "_with_reset", "2026-10-03 15:30:12+09:00"},
		{"", "Resets in 25h57m34s", "_with_hint", "Resets in 25h57m34s"},
		{"", "", "", ""},
	} {
		record := map[string]any{"kind": "event", "type": "workflow.rate_limited",
			"payload": map[string]any{"retry_after_at": c.at, "retry_after_text": c.hint}}
		if got := presentRecord(record, local); got.Params["retry_at"] != c.display ||
			got.MessageKey != diagnosticMessages+"workflow_rate_limited"+c.suffix || got.Tone != "warning" {
			t.Fatal(got)
		}
	}
}
