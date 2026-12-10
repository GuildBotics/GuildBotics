package observability

// Runs are recorded as the Python version records them (the cases of
// records/golden/diagnostics.json, which tests/guildbotics/test_records_golden.py
// runs through the Python version's writer and reader), and traces keep
// their correlation apart.

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// dgFailed is a failure named by its error type.
type dgFailed string

func (f dgFailed) Error() string     { return string(f) }
func (f dgFailed) ErrorType() string { return string(f) }

// dgNormalized replaces the values that differ between runs, as the fixture
// spells them; each timestamp is checked to be the Python version's local
// ISO 8601 first.
func dgNormalized(t *testing.T, value any, traceID string) any {
	t.Helper()
	switch v := value.(type) {
	case map[string]any:
		out := map[string]any{}
		for key, item := range v {
			if key != "timestamp" {
				out[key] = dgNormalized(t, item, traceID)
				continue
			}
			stamp, _ := item.(string)
			if _, err := time.Parse("2006-01-02T15:04:05.000000-07:00", stamp); err != nil {
				t.Fatalf("%s: %v", stamp, err)
			}
			out[key] = "<timestamp>"
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = dgNormalized(t, item, traceID)
		}
		return out
	case string:
		return strings.ReplaceAll(v, traceID, "<trace>")
	}
	return value
}

// dgIndex is the normalized index of root.
func dgIndex(t *testing.T, root, traceID string) []any {
	t.Helper()
	return dgNormalized(t, dgRecords(t, filepath.Join(dgRun(root), "diagnostics.jsonl")), traceID).([]any)
}

func dgSucceed(context.Context) (struct{}, error) { return struct{}{}, nil }

// A run that finishes, fails or is cancelled is recorded in the index and
// its transcript as the fixture has it.
func TestARunIsRecordedAsTheFixtureHasIt(t *testing.T) {
	for _, c := range dgFixture(t, "diagnostics").([]any) {
		root := t.TempDir()
		fields := func(name string) string { return asText(get(c, "trace", name)) }
		trace := OpenTrace(dgOpen(root), fields("source")).Person(fields("person_id")).Workflow(fields("workflow"))
		attributes, _ := asObject(get(c, "trace", "attributes"))
		for key, value := range attributes {
			trace = trace.Attribute(key, value)
		}
		command, person := asText(get(c, "run", "command")), asText(get(c, "run", "person"))
		ends := get(c, "run", "ends")
		run := func(context.Context) (struct{}, error) {
			return struct{}{}, dgFailed(asText(get(ends, "failed", "error_type")))
		}
		ctx := context.Background()
		switch {
		case eqStr(ends, "finished"):
			run = dgSucceed
		case eqStr(ends, "cancelled"):
			// Stopped while it runs, as a dropped future is.
			var cancel context.CancelFunc
			ctx, cancel = context.WithCancel(ctx)
			run = func(ctx context.Context) (struct{}, error) {
				cancel()
				<-ctx.Done()
				return struct{}{}, ctx.Err()
			}
		}
		if _, err := RunCommand(ctx, trace, command, person, run); (err == nil) != eqStr(ends, "finished") {
			t.Fatalf("%s: %v", asText(get(c, "id")), err)
		}
		id := trace.ID()
		dgWant(t, dgIndex(t, root, id), get(c, "index"), get(c, "id"))
		transcript := dgRecords(t, filepath.Join(dgRun(root), "sessions", id+".jsonl"))
		dgWant(t, dgNormalized(t, transcript, id), get(c, "transcript"), get(c, "id"))
	}
}

// Each trace is named by a fresh id of 32 hexadecimal digits.
func TestEachTraceIsNamedByAFreshID(t *testing.T) {
	diagnostics := dgOpen(t.TempDir())
	a, b := OpenTrace(diagnostics, "manual"), OpenTrace(diagnostics, "manual")
	if a.ID() == b.ID() {
		t.Fatal(a.ID())
	}
	if len(a.ID()) != 32 || strings.Trim(a.ID(), "0123456789abcdefABCDEF") != "" {
		t.Fatal(a.ID())
	}
}

// A run that panics ends as failed, and the panic goes on.
func TestARunThatPanicsEndsAsFailed(t *testing.T) {
	root := t.TempDir()
	trace := OpenTrace(dgOpen(root), "manual")
	panicked := make(chan any, 1)
	go func() {
		defer func() { panicked <- recover() }()
		_, _ = RunCommand(context.Background(), trace, "c", "p",
			func(context.Context) (struct{}, error) { panic("a defect") })
	}()
	if <-panicked == nil {
		t.Fatal("the panic was swallowed")
	}
	index := dgIndex(t, root, trace.ID())
	ended := index[len(index)-1]
	dgWant(t, get(ended, "type"), "command.failed")
	dgWant(t, get(ended, "payload", "error_type"), "panic")
}

// Joined operations share the owner's trace and nest their spans, without
// recording boundaries of their own.
func TestJoinedOperationsShareTraceAndNestedSpansWithoutRecordingBoundaries(t *testing.T) {
	store := dgOpen(t.TempDir())
	owner := OpenTrace(store, "manual")
	joined := JoinTrace(store, owner.ID()).Person("rowan").Attribute("target.title", "work")
	first := joined.Span("provider")
	first.Event("span.started", map[string]any{})
	first.Span("nested").Event("span.finished", map[string]any{})
	first.Event("span.finished", map[string]any{})
	joined.Event("target.recorded", map[string]any{})
	detail := dgDetail(t, store, owner.ID())
	dgWant(t, get(detail, "summary", "status"), "running")
	dgWant(t, get(detail, "summary", "title"), "work")
	records, _ := asArray(get(detail, "records"))
	if len(records) != 4 {
		t.Fatalf("records %d", len(records))
	}
	for _, r := range records {
		dgWant(t, get(r, "trace_id"), owner.ID())
		dgWant(t, get(r, "person_id"), "rowan")
		dgWant(t, get(r, "source"), "")
		if strings.HasPrefix(asText(get(r, "type")), "command.") {
			t.Fatalf("a boundary was recorded: %s", compact(r))
		}
	}
	field := func(i int, key string) any { return get(records[i], key) }
	dgWant(t, field(0, "span_id"), field(2, "span_id"))
	dgWant(t, field(0, "call_id"), field(2, "call_id"))
	if equal(field(0, "call_id"), field(1, "call_id")) {
		t.Fatal("a nested span shares its parent's call")
	}
	dgWant(t, field(1, "parent_id"), field(0, "span_id"))
	dgWant(t, field(0, "parent_id"), nil)
	dgWant(t, field(3, "span_id"), nil)
	dgWant(t, field(1, "span"), "nested")
	dgWant(t, field(0, "attributes"), map[string]any{"target.title": "work"})
}

// Concurrent traces cannot inherit each other's correlation.
func TestConcurrentTracesCannotInheritEachOthersCorrelation(t *testing.T) {
	store := dgOpen(t.TempDir())
	var wg sync.WaitGroup
	ids := map[string]string{}
	for _, person := range []string{"a", "b"} {
		trace := OpenTrace(store, "test").Person(person)
		ids[person] = trace.ID()
		wg.Go(func() { trace.Span("operation").Event("span.finished", map[string]any{}) })
	}
	wg.Wait()
	for person, id := range ids {
		detail := dgDetail(t, store, id)
		records, _ := asArray(get(detail, "records"))
		if len(records) == 0 {
			t.Fatalf("%s: no records", person)
		}
		dgWant(t, get(records[0], "person_id"), person)
		dgWant(t, get(records[0], "trace_id"), id)
	}
}

// Command output is io in the transcript, before the end, and kept out of
// the index.
func TestOutputIsIoInTheTranscriptBeforeTheEndAndNotInTheIndex(t *testing.T) {
	for _, fail := range []bool{false, true} {
		root := t.TempDir()
		diagnostics := dgOpen(root)
		trace := OpenTrace(diagnostics, "manual").Person("rowan")
		_, _ = RunCommand(context.Background(), trace, "look", "rowan", func(context.Context) (struct{}, error) {
			trace.CommandOutput("look", "rowan", "")
			trace.CommandOutput("look", "rowan", "result 日本語\n")
			if fail {
				return struct{}{}, dgFailed("CommandError")
			}
			return struct{}{}, nil
		})
		detail := dgDetail(t, diagnostics, trace.ID())
		records, _ := asArray(get(detail, "records"))
		if len(records) != 3 {
			t.Fatalf("records %d", len(records))
		}
		dgWant(t, get(records[1], "kind"), "io")
		dgWant(t, get(records[1], "type"), "command.output")
		dgWant(t, get(records[1], "payload"), map[string]any{"output": "result 日本語\n"})
		dgWant(t, get(detail, "summary", "event_count"), uint64(2))
		status := "success"
		if fail {
			status = "failed"
		}
		dgWant(t, get(detail, "summary", "status"), status)
		for _, r := range dgRecords(t, filepath.Join(dgRun(root), "diagnostics.jsonl")) {
			if strings.Contains(compact(r), "result 日本語") {
				t.Fatal("the output is in the index")
			}
		}
	}
}
