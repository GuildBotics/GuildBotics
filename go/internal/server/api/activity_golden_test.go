package api

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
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

func TestFrozenActivityLinks(t *testing.T) {
	for _, raw := range diagnosticArray(goldenRecord(t, "activity-links")) {
		row := jsonObject(raw)
		t.Run(jsonTextField(row, "test"), func(t *testing.T) {
			args := jsonObject(row["arguments"])
			name := jsonTextField(row, "function")
			if name == "dedupe_links" {
				sameGoldenRecord(t, observability.Dedupe(diagnosticArray(args["links"])), row["expected"])
				return
			}
			record := jsonObject(args["record"])
			if record == nil {
				record = map[string]any{}
			}
			record["attributes"], record["payload"] = args["attributes"], args["payload"]
			if stamp, ok := args["timestamp"]; ok {
				record["timestamp"] = stamp
			}
			links := observability.LinksWith(record, memoryActivityLink)
			var got any = links
			kind := func(v any) string { return jsonTextField(jsonObject(v), "kind") }
			switch name {
			case "links_from_attributes":
				got = slices.DeleteFunc(links, func(v any) bool { return kind(v) == "doc" || kind(v) == "commit" })
			case "links_from_record":
			case "source_links_from_payload":
				got = slices.DeleteFunc(links, func(v any) bool { return kind(v) != "external" })
			case "doc_link_from_memory", "memory_diagnostics_url":
				got = nil
				for _, link := range links {
					if kind(link) == "doc" {
						got = link
						if name == "memory_diagnostics_url" {
							got = jsonObject(link)["url"]
						}
						break
					}
				}
			default:
				t.Fatalf("unknown fixture function %q", name)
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

func TestFrozenRecordPresentations(t *testing.T) {
	fixture := jsonObject(goldenRecord(t, "shared-records"))
	for _, raw := range diagnosticArray(fixture["presentations"]) {
		row := jsonObject(raw)
		record := jsonObject(row["raw"])
		t.Run(jsonTextField(record, "type"), func(t *testing.T) {
			sameGoldenRecord(t, presentRecord(record, time.UTC), row["expected"])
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

func TestScreenFixtureTraceDetailsPreserveRecordPresentations(t *testing.T) {
	expected := jsonObject(jsonObject(goldenRecord(t, "screens"))["expected"])
	root := t.TempDir()
	run := filepath.Join(root, ".guildbotics", "local", "run")
	if err := os.MkdirAll(filepath.Join(run, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	var index strings.Builder
	for _, raw := range diagnosticArray(expected["index"]) {
		index.WriteString(diagnosticJSON(raw) + "\n")
	}
	if err := os.WriteFile(filepath.Join(run, "diagnostics.jsonl"), []byte(index.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, raw := range jsonObject(expected["sessions"]) {
		if err := os.WriteFile(filepath.Join(run, "sessions", name), []byte(raw.(string)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	store := observability.NewRecorder(nil).Diagnostics(root)
	api := &API{now: func() time.Time { return time.Now().UTC() }}
	for _, raw := range diagnosticArray(expected["trace_details"]) {
		id := jsonTextField(jsonObject(raw), "trace_id")
		detail, err := store.TraceDetail(id, func(provider string) string { return provider + " thread" })
		if err != nil {
			t.Fatal(err)
		}
		got := diagnosticArray(jsonObject(api.presentTrace(detail))["records"])
		want := diagnosticArray(jsonObject(raw)["records"])
		if len(got) != len(want) {
			t.Fatalf("%s: %d records, want %d", id, len(got), len(want))
		}
		for i, row := range got {
			sameGoldenRecord(t, jsonObject(row)["presentation"], jsonObject(want[i])["presentation"])
		}
	}
}

func TestTimelineAndDiagnosticsAgreeAtEveryExecutionStage(t *testing.T) {
	for _, c := range []struct {
		events      []string
		state, want string
	}{
		{[]string{"span.finished"}, "running", "running"},
		{[]string{"span.finished", "command.finished"}, "succeeded", "success"},
		{[]string{"span.finished", "command.failed"}, "failed", "failed"},
		{[]string{"span.failed", "command.deferred"}, "deferred", "info"},
		{[]string{"span.finished", "command.finished", "workflow.completed"}, "succeeded", "success"},
		{[]string{"command.failed", "workflow.completion_missing", "chat_dispatch.retry_scheduled"}, "failed", "retry_scheduled"},
		{[]string{"workflow.rate_limited", "command.failed"}, "failed", "rate_limited"},
	} {
		t.Run(c.want, func(t *testing.T) {
			store := observability.NewRecorder(nil).Diagnostics(t.TempDir())
			attr := map[string]any{"target.url": "local://tickets/T-42", "target.label": "T-42", "target.kind": "ticket"}
			facts := []any{}
			for i, event := range append([]string{"command.started"}, c.events...) {
				record := map[string]any{"kind": "event", "type": event, "trace_id": "t-chat", "person_id": "alice",
					"timestamp": time.Date(2026, 7, 1, 10, 0, i, 0, time.UTC).Format(time.RFC3339), "source": "event_listener",
					"command": "chat", "attributes": attr, "payload": map[string]any{}}
				store.Record(record)
				if observability.IsDomainActivityEvent(event) {
					facts = append(facts, record)
				}
			}
			lifecycle := map[string]any{"trace_id": "t-chat", "person_id": "alice", "source": "event_listener", "command": "chat",
				"status": c.state, "started_at": "2026-07-01T10:00:00+00:00", "ended_at": "", "attributes": attr, "summary": "", "has_evidence": false}
			members := []any{map[string]any{"person_id": "alice", "name": "Alice", "person_type": "agent", "roles": []any{}}}
			sessions := observability.Sessions(members, []any{lifecycle}, facts, func(string) bool { return false }, func(key string, _ [][2]string) string { return key }, memoryActivityLink)
			if len(sessions) != 1 || jsonObject(sessions[0])["status"] != c.want {
				t.Fatal(sessions)
			}
			detail, err := store.TraceDetail("t-chat", nil)
			if err != nil || jsonObject(jsonObject(detail)["summary"])["status"] != c.want {
				t.Fatalf("%v, %v", detail, err)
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
