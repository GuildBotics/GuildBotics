package observability

// The diagnostics screens' reads of the index and the transcripts, which
// answer as the Python version answers.

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// dgBlackboxGolden names the offline production copy that
// TestExistingRecordEndpointsMatchProductionGolden reads (`go test -args
// -blackbox-golden=<dir>`).
var dgBlackboxGolden = flag.String("blackbox-golden", "", "the offline production copy of the record reads")

// dgChatThread names a chat trigger as the English screens do: the
// provider, capitalized, and "thread".
func dgChatThread(provider string) string {
	return strings.ToUpper(provider[:min(1, len(provider))]) + strings.ToLower(provider[min(1, len(provider)):]) + " thread"
}

// dgTraces is the trace summaries the store lists.
func dgTraces(t *testing.T, store Diagnostics, source, person, query, key, value *string, limit int) []any {
	t.Helper()
	listed, err := store.Traces(source, person, query, key, value, limit, dgChatThread)
	if err != nil {
		t.Fatal(err)
	}
	traces, ok := asArray(get(listed, "traces"))
	if !ok {
		t.Fatalf("no traces: %s", compact(listed))
	}
	return traces
}

// dgDetail is a trace's detail as the store reads it.
func dgDetail(t *testing.T, store Diagnostics, id string) any {
	t.Helper()
	detail, err := store.TraceDetail(id, dgChatThread)
	if err != nil {
		t.Fatal(err)
	}
	return detail
}

// dgWithoutPresentation is a trace detail without its records'
// `presentation`, which the screens' API adds (#648).
func dgWithoutPresentation(detail any) any {
	detail = clone(detail)
	records, _ := asArray(get(detail, "records"))
	for _, r := range records {
		if object, ok := r.(map[string]any); ok {
			delete(object, "presentation")
		}
	}
	return detail
}

// The activity timeline's targets survive a missing or unreadable local
// diagnostics index.
func TestSharedActivitySurvivesMissingOrUnreadableLocalDiagnostics(t *testing.T) {
	store := dgOpen(t.TempDir())
	if targets := store.ActivityTargets(); len(targets) != 0 {
		t.Fatalf("targets %v", targets)
	}
	if err := os.MkdirAll(store.index, 0o755); err != nil {
		t.Fatal(err)
	}
	if targets := store.ActivityTargets(); len(targets) != 0 {
		t.Fatalf("targets %v", targets)
	}
	if err := os.Remove(store.index); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store.index, []byte(`{"type":"log"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if targets := store.ActivityTargets(); len(targets) != 0 {
		t.Fatalf("targets %v", targets)
	}
}

// The activity timeline's targets are read from the same bounded window of
// the index as the frozen reader reads.
func TestActivityTargetsUseTheSameBoundedWindowAsTheFrozenReader(t *testing.T) {
	store := dgOpen(t.TempDir())
	if err := os.MkdirAll(filepath.Dir(store.index), 0o755); err != nil {
		t.Fatal(err)
	}
	text := `{"type":"target.recorded","trace_id":"expired"}` + "\n" +
		strings.Repeat(`{"type":"log"}`+"\n", indexRetained-1) +
		`{"type":"target.recorded","trace_id":"retained"}` + "\n"
	if err := os.WriteFile(store.index, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	targets := store.ActivityTargets()
	if len(targets) != 1 {
		t.Fatalf("targets %d", len(targets))
	}
	dgWant(t, get(targets[0], "trace_id"), "retained")
}

// The diagnostics screen's reads answer the records the Python version
// wrote as the Python version answers them, but for the presentation of
// each record (#648).
func TestDiagnosticsAnswersMatchPython(t *testing.T) {
	expected := get(dgFixture(t, "screens"), "expected")
	root := t.TempDir()
	run := dgRun(root)
	if err := os.MkdirAll(filepath.Join(run, "sessions"), 0o755); err != nil {
		t.Fatal(err)
	}
	var index strings.Builder
	indexed, _ := asArray(get(expected, "index"))
	for _, record := range indexed {
		index.WriteString(compact(record) + "\n")
	}
	if err := os.WriteFile(filepath.Join(run, "diagnostics.jsonl"), []byte(index.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	sessions, _ := asObject(get(expected, "sessions"))
	for name, content := range sessions {
		if err := os.WriteFile(filepath.Join(run, "sessions", name), []byte(asText(content)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	store := dgOpen(root)
	dgWant(t, map[string]any{"traces": dgTraces(t, store, nil, nil, nil, nil, nil, 200)}, get(expected, "traces"))
	details, _ := asArray(get(expected, "trace_details"))
	for _, detail := range details {
		id := asText(get(detail, "trace_id"))
		dgWant(t, dgDetail(t, store, id), dgWithoutPresentation(detail), id)
	}
	for _, c := range []struct {
		source, person, query, key, value *string
		count                             int
	}{
		{source: new("scheduled")},
		{person: new("other")},
		{query: new("result 日本語")},
		{query: new("look"), count: 3},
		{key: new("test"), value: new("success"), count: 1},
	} {
		if n := len(dgTraces(t, store, c.source, c.person, c.query, c.key, c.value, 200)); n != c.count {
			t.Fatalf("%+v: %d traces", c, n)
		}
	}
	if n := len(dgTraces(t, store, nil, nil, nil, nil, nil, 1)); n != 1 {
		t.Fatalf("limit 1: %d traces", n)
	}
}

// The record reads answer an offline copy of production's records as the
// Python version answered them, but for the presentation of each record
// (#648). It runs only when -blackbox-golden names the copy, and never
// prints a record's values.
func TestExistingRecordEndpointsMatchProductionGolden(t *testing.T) {
	root := *dgBlackboxGolden
	if root == "" {
		t.Skip("-blackbox-golden must name the offline production copy")
	}
	workspace := t.TempDir()
	for _, dir := range []string{".guildbotics/local/run", ".guildbotics/state/task-runs", ".guildbotics/state/documents/memory_events"} {
		if err := os.CopyFS(filepath.Join(workspace, dir), os.DirFS(filepath.Join(root, "workspace", dir))); err != nil {
			t.Fatal(err)
		}
	}
	diagnostics := dgOpen(workspace)
	if err := diagnostics.StartSystemSession("golden-reader"); err != nil {
		t.Fatal(err)
	}
	read := func(name string) any {
		return dgReadJSON(t, filepath.Join(root, "golden", name))
	}
	expected := read("diagnostics__traces.json")
	actual := dgTraces(t, diagnostics, nil, nil, nil, nil, nil, 1000)
	wanted, _ := asArray(get(expected, "traces"))
	if !equal(map[string]any{"traces": actual}, expected) {
		fields, missing := map[string]int{}, 0
		for _, want := range wanted {
			found := -1
			for i, got := range actual {
				if equal(get(got, "trace_id"), get(want, "trace_id")) {
					found = i
				}
			}
			if found < 0 {
				missing++
				continue
			}
			members, _ := asObject(want)
			for key, value := range members {
				if !equal(get(actual[found], key), value) {
					fields[key]++
				}
			}
		}
		t.Fatalf("diagnostics/traces differs: actual %d, expected %d, missing %d, fields %v",
			len(actual), len(wanted), missing, fields)
	}
	for count, trace := range wanted {
		id := asText(get(trace, "trace_id"))
		want := dgWithoutPresentation(read(fmt.Sprintf("diagnostics__traces__%s.json", id)))
		if !equal(dgDetail(t, diagnostics, id), want) {
			t.Fatalf("diagnostics/traces/<id> differs at entry %d", count)
		}
	}
	t.Logf("Matched diagnostics/traces and %d trace-detail responses", len(wanted))
}
