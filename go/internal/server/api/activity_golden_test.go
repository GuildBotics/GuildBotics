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
	record := map[string]any{"kind": "event", "type": "workflow.rate_limited",
		"payload": map[string]any{"retry_after_at": "2026-11-01T03:00:00Z"}}
	local := time.FixedZone("fixture", 9*60*60)
	if got := presentRecord(record, local); got.Params["retry_at"] != "2026-11-01 12:00:00+09:00" ||
		got.MessageKey != diagnosticMessages+"workflow_rate_limited_with_reset" {
		t.Fatal(got)
	}
}
