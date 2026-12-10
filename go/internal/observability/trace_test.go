package observability

import (
	"encoding/json/jsontext"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestACommandIsRecordedBetweenItsStartAndHowItEnded(t *testing.T) {
	t.Parallel()
	workspace := t.TempDir()
	attributes := `{"run.entry":"command","server.instance_id":"fixture-instance"}`
	trace := Trace{Workspace: workspace, ID: NewTraceID(), Source: "manual", Attributes: jsontext.Value(attributes), Log: slog.New(slog.DiscardHandler)}
	trace.RunCommand("functions/get_os_ui_language", "fixture-member", func() *Failed {
		trace.Output("functions/get_os_ui_language", "fixture-member", "ja")
		return nil
	})
	message := "stopped"
	other := trace
	other.ID = "trace/../other"
	other.RunCommand("a/command", "fixture-member", func() *Failed {
		return &Failed{ErrorType: "CancelledError", Code: "cancelled", Message: &message}
	})
	run := filepath.Join(workspace, ".guildbotics", "local", "run")
	read := func(path string) []string {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	}
	// The local time, to the microsecond, with its offset.
	timestamp := regexp.MustCompile(`"timestamp":"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{6}(Z|[+-]\d\d:\d\d)"`)
	normalize := func(line string) string { return timestamp.ReplaceAllString(line, `"timestamp":"T"`) }
	id := trace.ID
	common := `"trace_id":"` + id + `","span_id":null,"parent_id":null,"call_id":null,"span":"","source":"manual","person_id":"fixture-member","command":"functions/get_os_ui_language","workflow":"","attributes":` + attributes
	started := `{"kind":"event","type":"command.started",` + common + `,"payload":{"command":"functions/get_os_ui_language","person":"fixture-member"},"timestamp":"T"}`
	finished := `{"kind":"event","type":"command.finished",` + common + `,"timestamp":"T","payload":{"command":"functions/get_os_ui_language","person":"fixture-member","event_count":2,"log_count":0,"error_count":0,"span_count":0}}`
	want := []string{
		started,
		`{"kind":"io","type":"command.output",` + common + `,"payload":{"output":"ja"},"timestamp":"T"}`,
		finished,
	}
	got := read(filepath.Join(run, "sessions", id+".jsonl"))
	for i := range max(len(got), len(want)) {
		if i >= len(got) || i >= len(want) || normalize(got[i]) != want[i] {
			t.Errorf("transcript %d: %v", i, got)
			break
		}
	}
	index := read(filepath.Join(run, "diagnostics.jsonl"))
	pointer := `{"kind":"event","type":"session.pointer","timestamp":"T","trace_id":"` + id + `","span_id":null,"parent_id":null,"call_id":null,"span":"","source":"manual","person_id":"fixture-member","command":"functions/get_os_ui_language","workflow":"","attributes":{"run.entry":"command","server.instance_id":"fixture-instance","session.path":"sessions/` + id + `.jsonl"},"payload":{"path":"sessions/` + id + `.jsonl"}}`
	if len(index) != 6 || normalize(index[0]) != pointer || normalize(index[1]) != started || normalize(index[2]) != finished {
		t.Errorf("index %v", index)
	}
	failed := normalize(index[5])
	if !strings.Contains(failed, `"type":"command.failed","trace_id":"trace/../other"`) ||
		!strings.HasSuffix(failed, `"payload":{"command":"a/command","person":"fixture-member","error_type":"CancelledError","code":"cancelled","message":"stopped","event_count":2,"log_count":0,"error_count":1,"span_count":0}}`) ||
		!strings.Contains(index[3], `"sessions/trace-..-other.jsonl"`) {
		t.Errorf("the failed run %v", index[3:])
	}
}

func TestAPanickingCommandIsRecordedAsFailedAndPanicsOn(t *testing.T) {
	t.Parallel()
	workspace := t.TempDir()
	trace := Trace{Workspace: workspace, ID: NewTraceID(), Source: "manual", Log: slog.New(slog.DiscardHandler)}
	func() {
		defer func() {
			if recover() != "fixture panic" {
				t.Error("the panic stopped at the trace")
			}
		}()
		trace.RunCommand("a/command", "fixture-member", func() *Failed { panic("fixture panic") })
	}()
	data, err := os.ReadFile(filepath.Join(workspace, ".guildbotics", "local", "run", "sessions", trace.ID+".jsonl"))
	if err != nil || !strings.HasSuffix(string(data),
		`"payload":{"command":"a/command","person":"fixture-member","error_type":"panic","code":"","event_count":2,"log_count":0,"error_count":1,"span_count":0}}`+"\n") {
		t.Errorf("%s %v", data, err)
	}
}
