package observability_test

// The shared records under state/, as both hosts write them.

import (
	"encoding/json/v2"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/sampling"
	"guildbotics/go/internal/observability"
)

// srLater is a fixed instant later than any file this test run writes.
var srLater = time.Date(2999, 1, 1, 0, 0, 0, 0, time.UTC)

func srFixture(t *testing.T) any {
	t.Helper()
	return srReadJSON(t, "../../../records/golden/shared-records.json")
}

func srRedactor() observability.Redactor {
	return observability.NewRedactor([]string{"synthetic-secret"})
}

func srMust(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func srParse(t *testing.T, text string) any {
	t.Helper()
	v, err := base.ParseJSON([]byte(text))
	srMust(t, err)
	return v
}

func srReadJSON(t *testing.T, path string) any {
	t.Helper()
	data, err := os.ReadFile(path)
	srMust(t, err)
	return srParse(t, string(data))
}

func srWriteFile(t *testing.T, path, body string) {
	t.Helper()
	srMust(t, os.MkdirAll(filepath.Dir(path), 0o755))
	srMust(t, os.WriteFile(path, []byte(body), 0o644))
}

// srJSON is v as serde_json writes it, keys sorted, so two values compare
// as Value == Value; Go structs are written through their JSON form first.
func srJSON(t *testing.T, v any) string {
	t.Helper()
	switch v.(type) {
	case nil, bool, string, uint64, int64, int, float64, []any, map[string]any:
	default:
		data, err := base.EncodeJSON(v)
		srMust(t, err)
		v = srParse(t, string(data))
	}
	text, err := base.CompactJSON(v)
	srMust(t, err)
	return text
}

func srEqual(t *testing.T, actual, expected any, context ...any) {
	t.Helper()
	if a, e := srJSON(t, actual), srJSON(t, expected); a != e {
		t.Fatalf("%v\nactual:   %s\nexpected: %s", context, a, e)
	}
}

// srGet is v[key][key]..., null where a member is missing.
func srGet(v any, keys ...any) any {
	for _, key := range keys {
		switch k := key.(type) {
		case string:
			object, _ := v.(map[string]any)
			v = object[k]
		case int:
			items, _ := v.([]any)
			if k >= len(items) {
				return nil
			}
			v = items[k]
		}
	}
	return v
}

func srLen(v any) int {
	items, _ := v.([]any)
	return len(items)
}

func srAt(t *testing.T, s string) time.Time {
	t.Helper()
	at, err := base.ParseRFC3339(s)
	srMust(t, err)
	return at
}

func srAttributes(pairs ...string) map[string]string {
	attributes := map[string]string{}
	for i := 0; i+1 < len(pairs); i += 2 {
		attributes[pairs[i]] = pairs[i+1]
	}
	return attributes
}

func srSeed(t *testing.T, id string) observability.RunRecord {
	t.Helper()
	record, err := observability.ParseRunRecord([]byte(`{"run_id":` + strconv.Quote(id) + `,"work_kind":"ticket",
		"execution_mode":"autonomous","member_id":"p1","device_id":"device-1","source":"routine",
		"started_at":"<now>","attributes":{"target.title":"synthetic-secret"}}`))
	srMust(t, err)
	return record
}

func srFinish(state observability.RunState, summary, now string) observability.RunFinish {
	return observability.RunFinish{State: state, Summary: summary, Attributes: map[string]string{}, Now: now}
}

func srTransaction(t *testing.T, root string, apply func(w *base.Writer) error) {
	t.Helper()
	srMust(t, base.NewSharedWrites(root, "").Transaction(apply))
}

func srRead(t *testing.T, runs observability.RunStore, id string) observability.RunRecord {
	t.Helper()
	record, err := runs.Read(id)
	srMust(t, err)
	if record == nil {
		t.Fatalf("run %s is missing", id)
	}
	return *record
}

func srDiagnostics(root string) observability.Diagnostics {
	return observability.NewRecorder(slog.New(slog.DiscardHandler)).Diagnostics(root)
}

// srChatThread names a chat trigger as the English screens do.
func srChatThread(provider string) string {
	return strings.ToUpper(provider[:min(1, len(provider))]) + strings.ToLower(provider[min(1, len(provider)):]) + " thread"
}

func srTraces(t *testing.T, d observability.Diagnostics, source, query *string, limit int) []any {
	t.Helper()
	list, err := d.Traces(source, nil, query, nil, nil, limit, srChatThread)
	srMust(t, err)
	traces, _ := srGet(list, "traces").([]any)
	return traces
}

func srTraceDetail(t *testing.T, d observability.Diagnostics, id string) any {
	t.Helper()
	detail, err := d.TraceDetail(id, srChatThread)
	srMust(t, err)
	return detail
}

// A run still running when the server takes over ends interrupted at its
// latest fact or evidence, comparing instants across months and offsets, and
// recovering twice changes nothing.
func TestAbandonedRunsEndAtTheLatestFactOrEvidenceAcrossMonthsAndOffsets(t *testing.T) {
	root := t.TempDir()
	runs := observability.OpenRunStore(root)
	events := observability.OpenActivityEvents(root)
	srTransaction(t, root, func(w *base.Writer) error {
		for _, c := range [][2]string{{"fact", "routine"}, {"evidence", "manual"}, {"empty", "routine"}, {"done", "routine"}} {
			r := srSeed(t, c[0])
			r.StartedAt = "2026-10-31T23:00:00+00:00"
			r.Source = c[1]
			if _, err := runs.Start(w, r, observability.Redactor{}); err != nil {
				return err
			}
		}
		for _, id := range []string{"fact", "evidence"} {
			if _, err := runs.Append(w, srRead(t, runs, id), srParse(t, `{"kind":"evidence","evidence_type":"reply"}`),
				"2026-11-01T00:30:00Z", observability.Redactor{}); err != nil {
				return err
			}
		}
		for _, c := range [][2]string{{"fact", "2026-11-01T10:00:00+09:00"}, {"evidence", "2026-11-01T00:10:00Z"}, {"other", "2026-12-01T00:00:00Z"}} {
			fact := map[string]any{"type": "command.finished", "trace_id": c[0], "timestamp": c[1]}
			if _, err := events.Record(w, fact, observability.Redactor{}); err != nil {
				return err
			}
		}
		if _, err := runs.Finish(w, "done", srFinish(observability.Succeeded, "done", "2026-11-01T00:00:00Z"), observability.Redactor{}); err != nil {
			return err
		}
		return runs.InterruptRunning(w, events)
	})
	for _, c := range [][2]string{{"fact", "2026-11-01T01:00:00Z"}, {"evidence", "2026-11-01T00:30:00Z"}, {"empty", "2026-10-31T23:00:00Z"}} {
		r := srRead(t, runs, c[0])
		if r.Status != observability.Interrupted || r.FinishedAt == nil || !srAt(t, *r.FinishedAt).Equal(srAt(t, c[1])) || !r.LeftWorkUndone() {
			t.Fatalf("%s: %s", c[0], srJSON(t, r))
		}
	}
	if r := srRead(t, runs, "done"); r.Status != observability.Succeeded {
		t.Fatal(r.Status)
	}
	// A file the OS leaves among the runs is no run.
	srWriteFile(t, filepath.Join(root, ".guildbotics/state/task-runs/.DS_Store"), "stray")
	before, err := runs.Records()
	srMust(t, err)
	_, err = runs.MemberRecords("alice")
	srMust(t, err)
	srTransaction(t, root, func(w *base.Writer) error { return runs.InterruptRunning(w, events) })
	after, err := runs.Records()
	srMust(t, err)
	srEqual(t, after, before)
}

// Recovery skips damaged records and facts and still ends the readable runs,
// leaving the damaged files as they are, while strict reads still fail.
func TestRecoverySkipsDamagedHistoryAndPreservesReadableSiblings(t *testing.T) {
	root := t.TempDir()
	runs := observability.OpenRunStore(root)
	events := observability.OpenActivityEvents(root)
	state := filepath.Join(root, ".guildbotics/state")
	for _, c := range [][2]string{
		{"task-runs/broken/result.json", "broken"},
		{"task-runs/shape/result.json", "{}"},
		{"events/2026/11/broken.json", "broken"},
		{"events/2026/11/shape.json", "{}"},
		{"events/stray", "not a directory"},
	} {
		srWriteFile(t, filepath.Join(state, c[0]), c[1])
	}
	for _, path := range []string{"task-runs/unreadable/result.json", "events/2026/11/unreadable.json"} {
		srMust(t, os.MkdirAll(filepath.Join(state, path), 0o755))
	}
	srTransaction(t, root, func(w *base.Writer) error {
		for _, id := range []string{"good", "bad-time", "bad-id", "redirect"} {
			r := srSeed(t, id)
			r.StartedAt = "2026-11-01T00:00:00Z"
			if id == "bad-time" {
				r.StartedAt = "invalid"
			}
			if _, err := runs.Start(w, r, observability.Redactor{}); err != nil {
				return err
			}
		}
		path := filepath.Join(state, "task-runs/bad-id/result.json")
		invalid := srReadJSON(t, path).(map[string]any)
		invalid["run_id"] = "../invalid"
		if err := w.WriteJSON(path, invalid); err != nil {
			return err
		}
		if runtime.GOOS != "windows" {
			invalid["run_id"] = "back\\slash"
			if err := w.WriteJSON(filepath.Join(state, "task-runs/back\\slash/result.json"), invalid); err != nil {
				return err
			}
		}
		invalid["run_id"] = "broken"
		if err := w.WriteJSON(filepath.Join(state, "task-runs/redirect/result.json"), invalid); err != nil {
			return err
		}
		fact := map[string]any{"type": "command.finished", "trace_id": "good", "timestamp": "2026-11-01T00:10:00Z"}
		if _, err := events.Record(w, fact, observability.Redactor{}); err != nil {
			return err
		}
		return runs.InterruptRunning(w, events)
	})
	good := srRead(t, runs, "good")
	if good.Status != observability.Interrupted || good.FinishedAt == nil || *good.FinishedAt != "2026-11-01T00:10:00+00:00" {
		t.Fatal(srJSON(t, good))
	}
	if _, err := runs.Records(); err == nil {
		t.Fatal("workflow decision reads must remain strict")
	}
	if data, _ := os.ReadFile(filepath.Join(state, "task-runs/broken/result.json")); string(data) != "broken" {
		t.Fatal(string(data))
	}
}

func srSession(t *testing.T) observability.InteractiveSession {
	t.Helper()
	s, err := observability.InteractiveSessionFromValue(srParse(t, `{"trace_id":"trace-1","person_id":"p1",
		"workspace":"/workspace","host":"codex","thread_key":"thread","started_at":"2026-11-03T10:00:00+00:00",
		"last_seen_at":"2026-11-03T10:00:00+00:00","expires_at":"2026-11-03T10:30:00+00:00"}`))
	srMust(t, err)
	return s
}

// srPopulation writes one of each shared record: facts, a run, and a
// conversation, and answers them as written.
func srPopulation(t *testing.T, root string) map[string]any {
	t.Helper()
	var population map[string]any
	srTransaction(t, root, func(w *base.Writer) error {
		var events []any
		for _, kind := range []string{"ticket.comment", "command.failed", "diagnostics.completed"} {
			path, err := observability.OpenActivityEvents(root).Record(w, map[string]any{"event_id": kind, "type": kind,
				"timestamp": "2026-11-01T00:30:00+14:00", "person_id": "p1", "schema_version": 999,
				"payload":    map[string]any{"nested": []any{"synthetic-secret in error", strings.Repeat("界", 501)}, "stdout": "local only"},
				"attributes": map[string]any{"new_field": "synthetic-secret"}}, srRedactor())
			if err != nil {
				return err
			}
			events = append(events, srReadJSON(t, path))
		}
		runs := observability.OpenRunStore(root)
		incoming := srSeed(t, "run-1")
		incoming.Attributes["target.empty"] = ""
		incoming.WorkIdentity = observability.WorkIdentity{"key": "synthetic-secret" + strings.Repeat("x", 501)}
		if _, err := runs.Start(w, incoming, srRedactor()); err != nil {
			return err
		}
		if _, err := runs.Append(w, srSeed(t, "run-1"), srParse(t, `{"kind":"evidence","evidence_type":"issue_comment",
			"payload":{"text":"synthetic-secret","messages":["local"]}}`), "<now>", srRedactor()); err != nil {
			return err
		}
		run, err := runs.Finish(w, "run-1", observability.RunFinish{State: observability.Failed, Summary: "synthetic-secret",
			Attributes: srAttributes("target.title", "later", "target.url", "ticket/1", "target.empty", "filled"), Now: "<now>"}, srRedactor())
		if err != nil {
			return err
		}
		sessions := observability.OpenInteractiveSessions(root)
		for _, c := range []struct {
			command, status string
			attributes      map[string]string
		}{
			{"member ticket read", "success", srAttributes("target.title", "synthetic-secret", "local.path", "local")},
			{"member ticket comment", "failed", srAttributes("target.title", "later", "target.url", "ticket/1")},
		} {
			if _, err := sessions.Record(w, srSession(t), observability.SessionCommand{Command: c.command, Status: c.status,
				Attributes: c.attributes, Now: "2026-11-03T10:00:00+00:00"}, srRedactor()); err != nil {
				return err
			}
		}
		shared := srReadJSON(t, filepath.Join(root, ".guildbotics/state/sessions/trace-1.json"))
		population = map[string]any{"events": events, "run": srParse(t, srJSON(t, run)), "session": shared}
		return nil
	})
	return population
}

// The facts, run and conversation records written for the same inputs are
// the ones the fixture holds, which the Python host writes too.
func TestBothHostsWriteTheSameRecords(t *testing.T) {
	actual := srPopulation(t, t.TempDir())
	expected := srFixture(t)
	for _, key := range []string{"events", "run", "session"} {
		srEqual(t, actual[key], srGet(expected, key), key)
	}
}

// srInspectPopulation checks that every file under path is a JSON record of
// the current generation, and counts them.
func srInspectPopulation(t *testing.T, path string, count *int) {
	t.Helper()
	entries, err := os.ReadDir(path)
	srMust(t, err)
	for _, entry := range entries {
		child := filepath.Join(path, entry.Name())
		if entry.IsDir() {
			srInspectPopulation(t, child, count)
			continue
		}
		if filepath.Ext(child) != ".json" {
			t.Fatalf("unclassified record kind: %s", child)
		}
		srEqual(t, srGet(srReadJSON(t, child), "schema_version"), base.SharedRecordSchemaVersion, child)
		*count++
	}
}

// Every record written under state/ carries the current schema generation.
func TestEveryRecordActuallyWrittenUnderStateHasTheCurrentGeneration(t *testing.T) {
	root := t.TempDir()
	srPopulation(t, root)
	count := 0
	srInspectPopulation(t, filepath.Join(root, ".guildbotics/state"), &count)
	if count < 5 {
		t.Fatal(count)
	}
}

// Redaction walks unknown fields and arrays, drops local-only keys, bounds
// texts by characters, and masks before it truncates.
func TestRedactionWalksNewFieldsArraysUnicodeAndMasksBeforeTruncating(t *testing.T) {
	r := observability.NewRedactor([]string{"12345678", "1234567890", "short"})
	masked := r.Redact(map[string]any{
		"future": []any{map[string]any{"field": "1234567890 short"}, strings.Repeat("界", 501)},
		"stdout": "gone", "nested": map[string]any{"messages": []any{"gone"}, "value": true}})
	srEqual(t, srGet(masked, "future", 0, "field"), "*** short")
	if n := utf8.RuneCountInString(srGet(masked, "future", 1).(string)); n != 500 {
		t.Fatal(n)
	}
	srEqual(t, srGet(masked, "nested"), map[string]any{"value": true})
	if _, ok := masked.(map[string]any)["stdout"]; ok {
		t.Fatal("stdout was kept")
	}
	if got := r.Text(strings.Repeat("x", 498) + "1234567890"); got != strings.Repeat("x", 498)+"**" {
		t.Fatal(got)
	}
}

// An event window compares instants, including facts filed under another
// month by their offset, and leaves out only the command lifecycle.
func TestEventWindowsCompareInstantsAcrossMonthsAndOnlySkipCommandLifecycle(t *testing.T) {
	root := t.TempDir()
	srPopulation(t, root)
	instant := srAt(t, "2026-10-31T10:30:00Z")
	events, err := observability.OpenActivityEvents(root).ListBetween(instant, instant)
	srMust(t, err)
	if len(events) != 2 {
		t.Fatal(srJSON(t, events))
	}
	srEqual(t, srGet(events[0], "kind"), "diagnostics.completed")
	srEqual(t, srGet(events[1], "kind"), "ticket.comment")
	later, err := observability.OpenActivityEvents(root).ListBetween(instant.Add(time.Second), instant.Add(24*time.Hour))
	srMust(t, err)
	if len(later) != 0 {
		t.Fatal(srJSON(t, later))
	}
}

// A retry reopens a failed run keeping its evidence, but never a succeeded
// or unknown one; finishing an absent run is nothing, and run identifiers
// cannot leave the journal.
func TestRetriesKeepEvidenceButNeverReopenCompletedOrUnknownResults(t *testing.T) {
	root := t.TempDir()
	srPopulation(t, root)
	srTransaction(t, root, func(w *base.Writer) error {
		runs := observability.OpenRunStore(root)
		retry, err := runs.Start(w, srSeed(t, "run-1"), srRedactor())
		if err != nil {
			return err
		}
		if retry.Status != observability.Running || retry.FinishedAt != nil || len(retry.ProviderEvidence) != 1 ||
			retry.Attributes["target.title"] != "***" {
			t.Fatal(srJSON(t, retry))
		}
		for _, c := range []struct {
			state observability.RunState
			id    string
		}{{observability.Succeeded, "Succeeded"}, {observability.ResultUnknown, "ResultUnknown"}} {
			if _, err := runs.Start(w, srSeed(t, c.id), srRedactor()); err != nil {
				return err
			}
			finished, err := runs.Finish(w, c.id, srFinish(c.state, "ok", "<now>"), srRedactor())
			if err != nil {
				return err
			}
			again, err := runs.Start(w, srSeed(t, c.id), srRedactor())
			if err != nil {
				return err
			}
			srEqual(t, again, *finished, c.id)
		}
		absent, err := runs.Finish(w, "absent", srFinish(observability.Failed, "", "<now>"), srRedactor())
		if err != nil || absent != nil {
			t.Fatal(absent, err)
		}
		for _, id := range []string{"..", "a/b"} {
			if _, err := runs.Read(id); err == nil {
				t.Fatalf("read %q", id)
			}
		}
		return nil
	})
}

// A conversation keeps its identity up to its expiry, then rotates, and is
// scoped to its thread.
func TestInteractiveIdentityIsReusedAtExpiryThenRotatesAndIsScoped(t *testing.T) {
	root := t.TempDir()
	now := srAt(t, "2026-11-03T10:00:00Z")
	srTransaction(t, root, func(w *base.Writer) error {
		sessions := observability.OpenInteractiveSessions(root)
		touch := func(thread string, after time.Duration) string {
			s, err := sessions.StartOrTouch(w, "p1", "codex", thread, now.Add(after), 30*time.Minute)
			srMust(t, err)
			return s.TraceID
		}
		a := touch("thread", 0)
		if b := touch("thread", 30*time.Minute); a != b {
			t.Fatal("rotated at expiry")
		}
		c := touch("thread", 61*time.Minute)
		if a == c {
			t.Fatal("reused after expiry")
		}
		if d := touch("other", 61*time.Minute); c == d {
			t.Fatal("shared across threads")
		}
		return nil
	})
}

// A corrupt run record fails the strict journal read, while the timeline
// read skips it.
func TestStrictJournalReadsRejectCorruptionWhileTimelineSkipsIt(t *testing.T) {
	root := t.TempDir()
	srWriteFile(t, filepath.Join(root, ".guildbotics/state/task-runs/bad/result.json"), "{broken")
	runs := observability.OpenRunStore(root)
	if _, err := runs.Records(); err == nil {
		t.Fatal("a corrupt record was read")
	}
	now := srAt(t, "2026-11-03T10:00:00Z")
	records, err := runs.RecordsBetween(now, now)
	srMust(t, err)
	if len(records) != 0 {
		t.Fatal(srJSON(t, records))
	}
}

// Updating a run or a conversation written by another generation stamps
// the current generation.
func TestEveryUpdateOverwritesAForeignGeneration(t *testing.T) {
	root := t.TempDir()
	srPopulation(t, root)
	for _, relative := range []string{"task-runs/run-1/result.json", "sessions/trace-1.json"} {
		path := filepath.Join(root, ".guildbotics/state", relative)
		v := srReadJSON(t, path).(map[string]any)
		v["schema_version"] = 999
		srWriteFile(t, path, srJSON(t, v))
	}
	srTransaction(t, root, func(w *base.Writer) error {
		if _, err := observability.OpenRunStore(root).Append(w, srSeed(t, "run-1"),
			srParse(t, `{"kind":"note","message":"updated"}`), "<now>", srRedactor()); err != nil {
			return err
		}
		_, err := observability.OpenInteractiveSessions(root).Record(w, srSession(t), observability.SessionCommand{
			Command: "read", Status: "success", Attributes: map[string]string{}, Now: "<now>"}, srRedactor())
		return err
	})
	count := 0
	srInspectPopulation(t, filepath.Join(root, ".guildbotics/state"), &count)
}

// Every diagnostics of a workspace in a process shares the one system
// transcript, which ends with the counts read from disk, stays out of
// pruning while active, and is readable as a trace afterwards.
func TestSystemSessionsShareATranscriptAndFinishWithCountsFromDisk(t *testing.T) {
	root := t.TempDir()
	recorder := observability.NewRecorder(slog.New(slog.DiscardHandler))
	diagnostics := recorder.Diagnostics(root)
	if _, ok := diagnostics.SystemTraceID(); ok {
		t.Fatal("a system session before one started")
	}
	srMust(t, diagnostics.StartSystemSession("service-1"))
	activeTrace, ok := diagnostics.SystemTraceID()
	if !ok || !strings.HasPrefix(activeTrace, "system:system-") {
		t.Fatal(activeTrace)
	}
	srMust(t, diagnostics.StartSystemSession("service-2"))
	other := recorder.Diagnostics(root)
	other.Record(map[string]any{"kind": "log", "level": "ERROR", "message": "failure", "trace_id": nil})
	pruned, err := diagnostics.PruneTranscripts(srLater, 0)
	srMust(t, err)
	if len(pruned) != 0 {
		t.Fatal(pruned)
	}
	srMust(t, other.FinishSystemSession())
	srMust(t, diagnostics.FinishSystemSession())
	sessions := filepath.Join(root, ".guildbotics/local/run/sessions")
	entries, err := os.ReadDir(sessions)
	srMust(t, err)
	if len(entries) != 1 {
		t.Fatal(len(entries))
	}
	path := filepath.Join(sessions, entries[0].Name())
	data, err := os.ReadFile(path)
	srMust(t, err)
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatal(string(data))
	}
	first, last := srParse(t, lines[0]), srParse(t, lines[2])
	for key, count := range map[string]int{"event_count": 2, "log_count": 1, "error_count": 1} {
		srEqual(t, srGet(last, "payload", key), count, key)
	}
	if id := srGet(first, "attributes", "system_session_id"); activeTrace != "system:"+id.(string) {
		t.Fatal(activeTrace, id)
	}
	if _, ok := diagnostics.SystemTraceID(); ok {
		t.Fatal("the system session is still active")
	}
	detail := srTraceDetail(t, diagnostics, activeTrace)
	if n := srLen(srGet(detail, "records")); n != 3 {
		t.Fatal(n)
	}
	srEqual(t, srGet(detail, "transcript_available"), true)
	pruned, err = diagnostics.PruneTranscripts(srLater, 0)
	srMust(t, err)
	if len(pruned) != 1 || pruned[0] != path {
		t.Fatal(pruned)
	}
}

// The execution list leaves out the latest system session, shows an older
// one that never finished as interrupted and searchable by its records,
// while the latest one's detail is still running.
func TestSystemSummariesHideTheLatestAndMarkAbandonedProcessesInterrupted(t *testing.T) {
	diagnostics := srDiagnostics(t.TempDir())
	for _, c := range [][2]string{{"old", "01"}, {"latest", "02"}} {
		diagnostics.Record(map[string]any{"kind": "event", "type": "system.started", "trace_id": nil,
			"timestamp": "2026-11-" + c[1] + "T00:00:00Z", "attributes": map[string]any{"system_session_id": c[0]}})
	}
	traces := srTraces(t, diagnostics, nil, nil, 1000)
	if len(traces) != 1 {
		t.Fatal(srJSON(t, traces))
	}
	srEqual(t, srGet(traces[0], "trace_id"), "system:old")
	srEqual(t, srGet(traces[0], "status"), "interrupted")
	srEqual(t, srGet(traces[0], "command"), "Global / system")
	for _, c := range []struct {
		query string
		count int
	}{{"interrupted", 0}, {"status", 0}, {"system.started", 1}, {"Global", 1}, {"old", 1}} {
		if n := len(srTraces(t, diagnostics, nil, &c.query, 1000)); n != c.count {
			t.Fatal(c.query, n)
		}
	}
	srEqual(t, srGet(srTraceDetail(t, diagnostics, "system:latest"), "summary", "status"), "running")
	system := "system"
	if n := len(srTraces(t, diagnostics, &system, nil, 1000)); n != 0 {
		t.Fatal(n)
	}
}

// Every recorded completion stays terminal on a retry and its masked
// summary names the subject's trace.
func TestRecordedCompletionsRemainTerminalAndSupplyTheTraceTitle(t *testing.T) {
	root := t.TempDir()
	srTransaction(t, root, func(w *base.Writer) error {
		runs := observability.OpenRunStore(root)
		incoming := srSeed(t, "completed")
		incoming.StartedAt = "2026-11-03T10:00:00Z"
		for _, c := range []struct {
			completion observability.Completion
			id         string
		}{{observability.Done, "Done"}, {observability.Asking, "Asking"}, {observability.Blocked, "Blocked"}, {observability.AwaitingChecks, "AwaitingChecks"}} {
			incoming.RunID = c.id
			if _, err := runs.Start(w, incoming, srRedactor()); err != nil {
				return err
			}
			finished, err := runs.RecordCompletion(w, c.id, observability.RunCompletion{
				Result: observability.RunResult{SubjectType: "ticket", SubjectID: "ticket/1", SubjectURL: "ticket/1",
					Status: c.completion, WaitingFor: []string{}},
				MemberID: "p1", Summary: "Summary synthetic-secret\nnext line", Now: "2026-11-03T10:10:00Z"}, srRedactor())
			if err != nil {
				return err
			}
			again, err := runs.Start(w, incoming, srRedactor())
			if err != nil {
				return err
			}
			srEqual(t, again, finished, c.id)
			if finished.LeftWorkUndone() {
				t.Fatal(c.id)
			}
		}
		summaries, err := runs.SummariesBySubject()
		if err != nil {
			return err
		}
		if got := summaries[[2]string{"ticket/1", "p1"}]; got != "Summary ***\nnext line" {
			t.Fatal(got)
		}
		return nil
	})
	diagnostics := srDiagnostics(root)
	diagnostics.Record(map[string]any{"kind": "event", "type": "command.started", "trace_id": "trace", "person_id": "p1",
		"timestamp": "2026-11-03T10:00:00Z", "attributes": map[string]any{"target.url": "ticket/1"}})
	srEqual(t, srGet(srTraces(t, diagnostics, nil, nil, 10), 0, "title"), "Summary ***")
	srEqual(t, srGet(srTraceDetail(t, diagnostics, "trace"), "summary", "title"), "Summary ***")
}

// A recorded duration reads as the nearest float to its text, and serving
// it as JSON again keeps the same float.
func TestRecordedDurationsKeepTheSameFloatWhenServedAsJSON(t *testing.T) {
	// Python's JSON reader preserves the nearest representable float. Compare
	// with the standard parser so applying the same lossy JSON parser to both
	// sides cannot hide a changed duration in a file-to-file golden.
	for ticks := 1; ticks < 1000; ticks++ {
		decimal := strconv.FormatFloat(float64(ticks)/37.0, 'f', 17, 64)
		expected, err := strconv.ParseFloat(decimal, 64)
		srMust(t, err)
		record := srParse(t, `{"duration_ms":`+decimal+`}`)
		if got, _ := srGet(record, "duration_ms").(float64); got != expected {
			t.Fatal(decimal, got)
		}
		served := srParse(t, srJSON(t, record))
		if got, _ := srGet(served, "duration_ms").(float64); got != expected {
			t.Fatal(decimal, got)
		}
	}
}

// A completion recorded for each completion status and work kind writes the
// run record the fixture holds, and its summary names the subject.
func TestCompletedRecordsMatchPythonForEveryCompletionAndWorkKind(t *testing.T) {
	root := t.TempDir()
	completions, _ := srGet(srFixture(t), "completions").([]any)
	if len(completions) == 0 {
		t.Fatal("the fixture holds no completions")
	}
	srTransaction(t, root, func(w *base.Writer) error {
		runs := observability.OpenRunStore(root)
		for _, expected := range completions {
			id := srGet(expected, "run_id").(string)
			incoming := srSeed(t, id)
			incoming.WorkKind = id[:strings.LastIndexByte(id, '-')]
			incoming.Source = ""
			incoming.Attributes = map[string]string{}
			if _, err := runs.Start(w, incoming, srRedactor()); err != nil {
				return err
			}
			for _, kind := range []string{"issue_comment", "checks_awaited"} {
				item := map[string]any{"kind": "evidence", "evidence_type": kind, "payload": map[string]any{}}
				if _, err := runs.Append(w, incoming, item, "<now>", srRedactor()); err != nil {
					return err
				}
			}
			var result observability.RunResult
			if err := json.Unmarshal([]byte(srJSON(t, srGet(expected, "result"))), &result); err != nil {
				return err
			}
			actual, err := runs.RecordCompletion(w, id, observability.RunCompletion{Result: result, MemberID: "p1",
				Summary: "completed", Now: "<now>"}, srRedactor())
			if err != nil {
				return err
			}
			srEqual(t, actual, expected, id)
			summaries, err := runs.SummariesBySubject()
			if err != nil {
				return err
			}
			if got := summaries[[2]string{"ticket/1", "p1"}]; got != "completed" {
				t.Fatal(id, got)
			}
		}
		return nil
	})
}

// A damaged entry of the device's conversation state does not reset the
// other conversations.
func TestCorruptedInteractiveEntryDoesNotResetOtherConversations(t *testing.T) {
	root := t.TempDir()
	now := srAt(t, "2026-11-03T10:00:00Z")
	srTransaction(t, root, func(w *base.Writer) error {
		sessions := observability.OpenInteractiveSessions(root)
		a, err := sessions.StartOrTouch(w, "p1", "codex", "", now, 30*time.Minute)
		if err != nil {
			return err
		}
		path := filepath.Join(root, ".guildbotics/local/run/interactive_trace_state.json")
		state := srReadJSON(t, path).(map[string]any)
		entries := state["sessions"].(map[string]any)
		for _, entry := range entries {
			delete(entry.(map[string]any), "thread_key")
			break
		}
		entries["broken"] = map[string]any{"trace_id": "broken"}
		if err := w.WriteJSON(path, state); err != nil {
			return err
		}
		b, err := sessions.StartOrTouch(w, "p1", "codex", "", now, 30*time.Minute)
		if err != nil {
			return err
		}
		if a.TraceID != b.TraceID {
			t.Fatal("the conversation was reset")
		}
		return nil
	})
}

// Evidence that creates its run keeps only the nonempty attributes, masked,
// as a start does.
func TestEvidenceCreatingARunAppliesTheSameAttributeBoundary(t *testing.T) {
	root := t.TempDir()
	srTransaction(t, root, func(w *base.Writer) error {
		incoming := srSeed(t, "new")
		incoming.Attributes["empty"] = ""
		record, err := observability.OpenRunStore(root).Append(w, incoming,
			srParse(t, `{"kind":"evidence","evidence_type":"issue_comment"}`), "<now>", srRedactor())
		if err != nil {
			return err
		}
		srEqual(t, record.Attributes, map[string]any{"target.title": "***"})
		return nil
	})
}

// Shared redaction masks only values of at least eight characters, counted
// as characters, in shared texts and local transcripts alike.
func TestSharedRedactionPreservesShortValuesAtTheEightCharacterBoundary(t *testing.T) {
	values := []string{"main", "five5", "sixsix", "seven77", "eight888", "界界界界界界界", "界界界界界界界界"}
	r := observability.NewRedactor(values)
	input := strings.Join(values, " / ")
	expected := "main / five5 / sixsix / seven77 / *** / 界界界界界界界 / ***"
	if got := r.Text(input); got != expected {
		t.Fatal(got)
	}
	srEqual(t, r.Local(map[string]any{"field": input}), map[string]any{"field": expected})
}

// Restarting a run that left work undone records a resumed fact with when
// it stood still, keeping the first start; a fresh or finished run records
// none.
func TestAResumedRunRecordsWhenItStoodStillAndAFreshOrFinishedOneDoesNot(t *testing.T) {
	root := t.TempDir()
	runs := observability.OpenRunStore(root)
	events := observability.OpenActivityEvents(root)
	start := func(w *base.Writer, id, at string) error {
		r := srSeed(t, id)
		r.StartedAt = at
		_, err := runs.Start(w, r, observability.Redactor{})
		return err
	}
	resources := &sampling.Resources{Runner: "fixture-runner", CPUs: 1, MemoryMiB: 64, Usage: sampling.Usage{CPUMs: new(uint64(123))}}
	srTransaction(t, root, func(w *base.Writer) error {
		for _, id := range []string{"undone", "done"} {
			if err := start(w, id, "2026-11-03T10:00:00Z"); err != nil {
				return err
			}
		}
		for id, state := range map[string]observability.RunState{"undone": observability.Interrupted, "done": observability.Succeeded} {
			finish := srFinish(state, "", "2026-11-03T10:10:00Z")
			finish.Resources = resources
			finish.Usage = new(observability.TokenUsage)
			finish.Usage.Add(map[string]any{"input_tokens": 8.0, "cached_input_tokens": 56.0, "cache_creation_input_tokens": 23.0, "output_tokens": 1.0, "other_tokens": 12.0})
			finish.Usage.Add(map[string]any{"input_tokens": 2.0, "output_tokens": 3.0})

			if _, err := runs.Finish(w, id, finish, observability.Redactor{}); err != nil {
				return err
			}
		}
		for _, id := range []string{"undone", "done"} {
			if err := start(w, id, "2026-11-03T11:00:00Z"); err != nil {
				return err
			}
		}
		return nil
	})
	for _, id := range []string{"undone", "done"} {
		r, err := runs.Read(id)
		srMust(t, err)
		if r.Attributes["usage.input_tokens"] != "10" || r.Attributes["usage.cached_input_tokens"] != "56" || r.Attributes["usage.cache_creation_input_tokens"] != "23" || r.Attributes["usage.output_tokens"] != "4" || r.Attributes["usage.other_tokens"] != "" {
			t.Fatalf("usage: %v", r.Attributes)
		}
		saved, hasResources := r.Attributes["resources"]
		if id == "done" {
			srEqual(t, srParse(t, saved), resources)
		}
		if hasResources != (id == "done") || r.Attributes["runner"] != "fixture-runner" {
			t.Fatalf("%s after restart: %v", id, r.Attributes)
		}
	}
	// chrono's DateTime<Utc>::MIN_UTC and MAX_UTC.
	minUTC := time.Date(-262143, 1, 1, 0, 0, 0, 0, time.UTC)
	maxUTC := time.Date(262142, 12, 31, 23, 59, 59, 999_999_999, time.UTC)
	all, err := events.ListBetween(minUTC, maxUTC)
	srMust(t, err)
	if len(all) != 1 {
		t.Fatal(srJSON(t, all))
	}
	srEqual(t, srGet(all[0], "kind"), observability.ResumedEvent)
	srEqual(t, srGet(all[0], "local_trace_id"), "undone")
	srEqual(t, srGet(all[0], "occurred_at"), "2026-11-03T11:00:00Z")
	srEqual(t, srGet(all[0], "payload"), map[string]any{"stopped_at": "2026-11-03T10:10:00Z", "stopped_status": "interrupted"})
	// The record keeps its first start; the fact holds the stillness.
	if r := srRead(t, runs, "undone"); r.StartedAt != "2026-11-03T10:00:00Z" {
		t.Fatal(r.StartedAt)
	}
}

// A conversation keeps each target it worked on (not only read) once, with
// when it was first and last worked on.
func TestAConversationKeepsEveryTargetItWorkedOnOnceWithWhen(t *testing.T) {
	root := t.TempDir()
	sessions := observability.OpenInteractiveSessions(root)
	record := func(url, action, now string) map[string]any {
		var saved map[string]any
		srTransaction(t, root, func(w *base.Writer) error {
			var err error
			saved, err = sessions.Record(w, srSession(t), observability.SessionCommand{Command: "member ticket comment",
				Status: "succeeded", Attributes: srAttributes("target.url", url, "target.kind", "ticket", "target.action", action),
				Now: now}, srRedactor())
			return err
		})
		return saved
	}
	record("http://hub.test/tickets/1", "", "2026-11-03T10:05:00+00:00")
	record("http://hub.test/tickets/2", "commented", "2026-11-03T10:10:00+00:00")
	// Only read: not a ticket it worked on.
	record("http://hub.test/tickets/3", "inspected", "2026-11-03T10:15:00+00:00")
	saved := record("http://hub.test/tickets/1", "commented", "2026-11-03T10:20:00+00:00")
	srEqual(t, srGet(saved, "attributes", "target.url"), "http://hub.test/tickets/1")
	srEqual(t, srGet(saved, "attributes", "target.action"), nil)
	srEqual(t, saved["targets"], srParse(t, `[
		{"target.kind":"ticket","target.url":"http://hub.test/tickets/1",
			"first_at":"2026-11-03T10:05:00+00:00","last_at":"2026-11-03T10:20:00+00:00"},
		{"target.action":"commented","target.kind":"ticket","target.url":"http://hub.test/tickets/2",
			"first_at":"2026-11-03T10:10:00+00:00","last_at":"2026-11-03T10:10:00+00:00"}]`))
}

// A named conversation stays one session through long work between member
// commands until a break of more than three hours; an unnamed one is cut
// after half an hour.
func TestANamedConversationStaysOneSessionUntilALongBreak(t *testing.T) {
	root := t.TempDir()
	sessions := observability.OpenInteractiveSessions(root)
	start := srAt(t, "2026-11-27T08:42:00Z")
	touch := func(thread string, minutes int) string {
		var traceID string
		srTransaction(t, root, func(w *base.Writer) error {
			s, err := sessions.StartOrTouch(w, "p1", "claude_code", thread,
				start.Add(time.Duration(minutes)*time.Minute), observability.IdleLimit(thread))
			traceID = s.TraceID
			return err
		})
		return traceID
	}
	conversation := touch("conversation", 0)
	// Half an hour of edits and tests without a member command: still the same.
	if touch("conversation", 37) != conversation || touch("conversation", 37+170) != conversation {
		t.Fatal("cut while it went on")
	}
	// More than three hours away: the conversation was left, and resumes anew.
	if touch("conversation", 37+170+181) == conversation {
		t.Fatal("kept after a long break")
	}
	// A client that does not name its conversation is cut after half an hour.
	unnamed := touch("", 0)
	if touch("", 29) != unnamed {
		t.Fatal("cut too soon")
	}
	if touch("", 29+31) == unnamed {
		t.Fatal("kept too long")
	}
}

func TestShortArgumentsInRuntimeDiagnostics(t *testing.T) {
	mask := observability.Redactor{}.WithArguments([]string{"name=tanaka", "佐藤", "limit=3", "a"})
	for _, tc := range []struct{ input, want string }{
		{"no such member: tanaka", "no such member: ***"},
		{"no such member: tanaka.", "no such member: ***."},
		{"cannot find tanaka. Try again", "cannot find ***. Try again"},
		{"tanakaが見つかりません", "***が見つかりません"},
		{"佐藤さんが見つかりません", "***さんが見つかりません"},
		{"値は3です。3が不正です", "値は***です。***が不正です"},
		{"config-3.yml 13 /tmp/a/file", "config-3.yml 13 /tmp/a/file"},
		{"3.14 a.txt data", "3.14 a.txt data"},
	} {
		if got := mask.Text(tc.input); got != tc.want {
			t.Errorf("Text(%q) = %q, want %q", tc.input, got, tc.want)
		}
		if got := mask.TextTail(tc.input); got != tc.want {
			t.Errorf("TextTail(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
}

func TestPunctuationArgumentsPreservePaths(t *testing.T) {
	mask := observability.Redactor{}.WithArguments([]string{".", "/", "-", "a"})
	const input = "config-3.yml 3.14 /tmp/a/file ./a /a --a _a"
	if got := mask.Text(input); got != input {
		t.Errorf("got %q, want %q", got, input)
	}
}
