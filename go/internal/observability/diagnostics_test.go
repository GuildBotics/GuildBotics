package observability

// The diagnostics index and transcripts, written as the Python version
// writes them.

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"guildbotics/go/internal/base"
)

// dgOpen is the diagnostics of root, as a process of its own opens them.
func dgOpen(root string) Diagnostics {
	return NewRecorder(slog.New(slog.DiscardHandler)).Diagnostics(root)
}

// dgParse is a JSON text as the records read it.
func dgParse(t *testing.T, text string) any {
	t.Helper()
	value, err := base.ParseJSON([]byte(text))
	if err != nil {
		t.Fatalf("%v: %s", err, text)
	}
	return value
}

// dgFixture is records/golden/<name>.json.
func dgFixture(t *testing.T, name string) any {
	t.Helper()
	return dgReadJSON(t, filepath.Join("../../../records/golden", name+".json"))
}

// dgReadJSON is the JSON file at path.
func dgReadJSON(t *testing.T, path string) any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return dgParse(t, string(data))
}

// dgRecords is the records of a JSONL file, every line of which reads.
func dgRecords(t *testing.T, path string) []any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	records := []any{}
	for _, line := range lines(string(data)) {
		records = append(records, dgParse(t, line))
	}
	return records
}

// dgRun is the diagnostics directory of root.
func dgRun(root string) string {
	return filepath.Join(root, ".guildbotics/local/run")
}

// dgWant fails unless got is want, as serde_json compares values.
func dgWant(t *testing.T, got, want any, context ...any) {
	t.Helper()
	if !equal(got, want) {
		t.Fatalf("%s\ngot:  %s\nwant: %s", fmt.Sprint(context...), compact(got), compact(want))
	}
}

// dgEvent is a record of trace with an attribute, as the unit tests of the
// Rust version write them.
func dgEvent(t *testing.T, trace, kind, eventType string) map[string]any {
	t.Helper()
	return dgParse(t, fmt.Sprintf(`{"kind":%q,"type":%q,"trace_id":%q,"payload":{},
		"timestamp":"2026-11-02T00:00:00+00:00","attributes":{"a":1}}`, kind, eventType, trace)).(map[string]any)
}

func dgTypes(records []any) []any {
	types := []any{}
	for _, r := range records {
		types = append(types, get(r, "type"))
	}
	return types
}

// A terminal event whose transcript append succeeded but whose index write
// failed is not appended again, and its index line is repaired.
func TestTerminalEventRepairsIndexAfterTranscriptAppendSucceeded(t *testing.T) {
	root := t.TempDir()
	diagnostics := dgOpen(root)
	if err := os.MkdirAll(diagnostics.index, 0o755); err != nil {
		t.Fatal(err)
	}
	original := dgEvent(t, "run", "event", "workflow.completed")
	if _, err := diagnostics.RecordOnce(original); err == nil {
		t.Fatal("an index that is a directory was written")
	}
	if err := os.Remove(diagnostics.index); err != nil {
		t.Fatal(err)
	}
	if written, err := dgOpen(root).RecordOnce(original); err != nil || written {
		t.Fatalf("written %v, %v", written, err)
	}
	dgWant(t, dgRecords(t, diagnostics.index), []any{original})
	if n := len(dgRecords(t, filepath.Join(diagnostics.sessions, "run.jsonl"))); n != 1 {
		t.Fatalf("transcript records %d", n)
	}
}

// A terminal event is deduplicated by the full transcript, across the
// process's concurrent writers and after a reopen, whatever the index
// keeps.
func TestTerminalEventDedupUsesFullTranscriptAcrossWritersAndReopens(t *testing.T) {
	root := t.TempDir()
	recorder := NewRecorder(slog.New(slog.DiscardHandler))
	var wg sync.WaitGroup
	written := make(chan bool, 8)
	for range 8 {
		wg.Go(func() {
			ok, err := recorder.Diagnostics(root).RecordOnce(dgEvent(t, "run", "event", "workflow.completed"))
			if err != nil {
				t.Error(err)
			}
			written <- ok
		})
	}
	wg.Wait()
	close(written)
	count := 0
	for ok := range written {
		if ok {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("written %d times", count)
	}
	// Index retention must never make an already persisted terminal event absent.
	diagnostics := recorder.Diagnostics(root)
	if err := os.WriteFile(diagnostics.index, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	once := func(d Diagnostics, trace, eventType string, want bool) {
		t.Helper()
		if ok, err := d.RecordOnce(dgEvent(t, trace, "event", eventType)); err != nil || ok != want {
			t.Fatalf("%s %s: written %v, %v", trace, eventType, ok, err)
		}
	}
	once(dgOpen(root), "run", "workflow.completed", false)
	if n := len(dgRecords(t, filepath.Join(diagnostics.sessions, "run.jsonl"))); n != 1 {
		t.Fatalf("transcript records %d", n)
	}
	once(diagnostics, "other", "workflow.completed", true)
	once(diagnostics, "run", "workflow.rate_limited", true)
}

// A transcript is named by its trace id when that is a plain name, else by
// the id's SHA-256.
func TestATranscriptIsNamedByTheTraceIDWhenItIsAPlainName(t *testing.T) {
	for id, want := range map[string]string{"0123abcd": "0123abcd", "system:a/b..c": "system-a-b..c", "..-x-..": "x"} {
		if got := safeID(id); got != want {
			t.Fatalf("%q: %q", id, got)
		}
	}
	for _, hashed := range []string{"", "//", strings.Repeat("a", 181)} {
		if name := safeID(hashed); len(name) != 64 || strings.Trim(name, "0123456789abcdef") != "" {
			t.Fatalf("%q: %q", hashed, name)
		}
	}
}

// The index holds a pointer to the transcript and the boundaries, and the
// end records the counts of the whole transcript.
func TestTheIndexHoldsAPointerAndTheBoundariesAndTheEndCountsAll(t *testing.T) {
	root := t.TempDir()
	diagnostics := dgOpen(root)
	diagnostics.Record(dgEvent(t, "t", "event", "command.started"))
	log := dgEvent(t, "t", "log", "")
	log["level"], log["span_id"] = "error", "s"
	diagnostics.Record(log)
	diagnostics.Record(dgEvent(t, "t", "event", "command.finished"))

	index := dgRecords(t, filepath.Join(dgRun(root), "diagnostics.jsonl"))
	dgWant(t, dgTypes(index), []any{"session.pointer", "command.started", "command.finished"})
	dgWant(t, get(index[0], "attributes"), dgParse(t, `{"a":1,"session.path":"sessions/t.jsonl"}`))
	dgWant(t, get(index[0], "payload"), dgParse(t, `{"path":"sessions/t.jsonl"}`))
	transcript := dgRecords(t, filepath.Join(dgRun(root), "sessions/t.jsonl"))
	if len(transcript) != 3 {
		t.Fatalf("transcript records %d", len(transcript))
	}
	counts := dgParse(t, `{"event_count":2,"log_count":1,"error_count":1,"span_count":1}`)
	dgWant(t, get(transcript[2], "payload"), counts)
	dgWant(t, get(index[2], "payload"), counts)
}

// A full index is rewritten in place, keeping its newest records.
func TestAFullIndexIsRewrittenInPlaceWithItsNewestRecords(t *testing.T) {
	root := t.TempDir()
	diagnostics := dgOpen(root)
	index := filepath.Join(dgRun(root), "diagnostics.jsonl")
	if err := os.MkdirAll(filepath.Dir(index), 0o755); err != nil {
		t.Fatal(err)
	}
	line := `{"pad":"` + strings.Repeat("x", 1000) + `","type":"old"}` + "\n"
	count := (indexMaxBytes + len(line) - 1) / len(line)
	if err := os.WriteFile(index, []byte("not json\n"+strings.Repeat(line, count)), 0o644); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(index)
	if err != nil {
		t.Fatal(err)
	}

	diagnostics.Record(dgEvent(t, "t", "event", "command.started"))
	kept, err := readRecords(index)
	if err != nil {
		t.Fatal(err)
	}
	if len(kept) != indexRetained {
		t.Fatalf("kept %d", len(kept))
	}
	dgWant(t, dgTypes(values(kept[indexRetained-2:])), []any{"session.pointer", "command.started"})
	after, err := os.Stat(index)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) {
		t.Fatal("the index was replaced rather than rewritten")
	}
}

// Each record of the shared fixture is routed to the transcript, and to the
// index exactly when the Python version indexes it.
func TestRustRoutesTheSharedFixture(t *testing.T) {
	for _, c := range dgFixture(t, "diagnostics-routing").([]any) {
		root := t.TempDir()
		record := get(c, "record").(map[string]any)
		dgOpen(root).Record(record)
		want := []any{"session.pointer"}
		if eqBool(get(c, "indexed"), true) {
			want = append(want, record["type"])
		}
		dgWant(t, dgTypes(dgRecords(t, filepath.Join(dgRun(root), "diagnostics.jsonl"))), want, compact(c))
		saved := dgRecords(t, filepath.Join(dgRun(root), "sessions/routing.jsonl"))
		if len(saved) != 1 {
			t.Fatalf("%s: saved %d", compact(c), len(saved))
		}
		for _, key := range []string{"kind", "type", "trace_id"} {
			dgWant(t, get(saved[0], key), record[key], compact(c))
		}
	}
}
