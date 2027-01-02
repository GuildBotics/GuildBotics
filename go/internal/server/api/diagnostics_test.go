package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/envtest"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/ops/toollogin"
	"guildbotics/go/internal/server/servertest"
	"guildbotics/go/internal/wire"
)

func diagnosticFields(t *testing.T, value any) map[string]any {
	t.Helper()
	row, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("want object, got %T", value)
	}
	return row
}

func diagnosticRows(t *testing.T, value any) []any {
	t.Helper()
	rows, ok := value.([]any)
	if !ok {
		t.Fatalf("want array, got %T", value)
	}
	return rows
}

func diagnosticRow(t *testing.T, value any, key, want string) map[string]any {
	t.Helper()
	for _, raw := range diagnosticRows(t, value) {
		if row := diagnosticFields(t, raw); row[key] == want {
			return row
		}
	}
	t.Fatalf("no %s=%s in %v", key, want, value)
	return nil
}

// Read the frozen presentations through the same trace detail as the desktop.
// The records include the index events and the fallback for future event types.
func TestFrozenRecordPresentations(t *testing.T) {
	t.Parallel()
	var fixture struct {
		Presentations []struct {
			Raw      map[string]any
			Expected map[string]any
		}
	}
	if err := json.Unmarshal(fileBytes(t, "../../../../records/golden/shared-records.json"), &fixture); err != nil {
		t.Fatal(err)
	}
	f := servertest.New(t, servertest.Options{})
	var transcript bytes.Buffer
	encoder := json.NewEncoder(&transcript)
	for i, row := range fixture.Presentations {
		row.Raw["trace_id"] = "presentations"
		row.Raw["timestamp"] = time.Unix(1800000000+int64(i), 0).UTC().Format(time.RFC3339)
		if err := encoder.Encode(row.Raw); err != nil {
			t.Fatal(err)
		}
	}
	replaceFixtureFile(t, filepath.Join(f.Workspace(), ".guildbotics/local/run/sessions/presentations.jsonl"), transcript.String())
	records := diagnosticTrace(t, f, "presentations")
	if len(records) == 0 || len(records) != len(fixture.Presentations) {
		t.Fatalf("got %d records for %d presentations", len(records), len(fixture.Presentations))
	}
	for i, row := range fixture.Presentations {
		if got := records[i]["presentation"]; !reflect.DeepEqual(got, row.Expected) {
			t.Errorf("%v: got %v, want %v", row.Raw["type"], got, row.Expected)
		}
	}
}

// The traces of the frozen screen records are answered as the screens read them.
func TestFrozenTraceDetails(t *testing.T) {
	t.Parallel()
	var fixture struct {
		Expected struct {
			Index    []json.RawMessage
			Sessions map[string]string
			Details  []map[string]any `json:"trace_details"`
		}
	}
	if err := json.Unmarshal(fileBytes(t, "../../../../records/golden/screens.json"), &fixture); err != nil {
		t.Fatal(err)
	}
	f := servertest.New(t, servertest.Options{})
	run := filepath.Join(f.Workspace(), ".guildbotics", "local", "run")
	var index bytes.Buffer
	for _, record := range fixture.Expected.Index {
		if err := json.Compact(&index, record); err != nil {
			t.Fatal(err)
		}
		index.WriteByte('\n')
	}
	replaceFixtureFile(t, filepath.Join(run, "diagnostics.jsonl"), index.String())
	for name, transcript := range fixture.Expected.Sessions {
		replaceFixtureFile(t, filepath.Join(run, "sessions", name), transcript)
	}
	if len(fixture.Expected.Details) == 0 {
		t.Fatal("no frozen traces")
	}
	for _, want := range fixture.Expected.Details {
		id := want["trace_id"].(string)
		if got := f.Call(t, "GET", api.Prefix+"/diagnostics/traces/"+id, nil).JSON(t); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %v, want %v", id, got, want)
		}
	}
}

// A trace's status is the last stage its execution came to: what became of
// the work precedes how the command ended.
func TestATraceTellsTheStageItsExecutionCameTo(t *testing.T) {
	t.Parallel()
	f := servertest.New(t, servertest.Options{})
	store := f.API.DiagnosticRecords()
	for i, stage := range []struct {
		events []string
		want   string
	}{
		{[]string{"span.finished"}, "running"},
		{[]string{"command.failed"}, "failed"},
		{[]string{"span.failed", "command.deferred"}, "info"},
		{[]string{"command.failed", "workflow.completed"}, "success"},
		{[]string{"workflow.completion_missing", "chat_dispatch.retry_scheduled"}, "retry_scheduled"},
		{[]string{"workflow.rate_limited", "command.failed"}, "rate_limited"},
	} {
		id := fmt.Sprintf("stage-%d", i)
		for second, event := range append([]string{"command.started"}, stage.events...) {
			store.Record(map[string]any{"kind": "event", "type": event, "trace_id": id, "person_id": "alice", "source": "event_listener",
				"command": "chat", "timestamp": time.Date(2026, 7, 1, 10, 0, second, 0, time.UTC).Format(time.RFC3339)})
		}
		detail := f.Call(t, "GET", api.Prefix+"/diagnostics/traces/"+id, nil).JSON(t)
		if got := diagnosticFields(t, detail["summary"])["status"]; got != stage.want {
			t.Errorf("%v: %v, want %s", stage.events, got, stage.want)
		}
	}
}

func TestTraceLabelsOutsideFrozenRecords(t *testing.T) {
	t.Parallel()
	f := servertest.New(t, servertest.Options{})
	labels := map[string]string{
		"command.resources":     "command_resources",
		"gateway.route_refused": "gateway_route_refused",
		"registered.operation":  "registered_operation",
	}
	store := f.API.DiagnosticRecords()
	for event := range labels {
		store.Record(map[string]any{"trace_id": "events", "kind": "event", "type": event, "timestamp": "2026-11-01T12:00:04Z"})
	}
	detail := f.Call(t, "GET", api.Prefix+"/diagnostics/traces/events", nil).JSON(t)
	for event, label := range labels {
		record := diagnosticRow(t, detail["records"], "type", event)
		p := diagnosticFields(t, record["presentation"])
		if p["label_fallback"] != event || p["label_key"] != "diagnostics.executions.eventTypes."+label {
			t.Errorf("%s: %v", event, p)
		}
	}
}

func TestDiagnosticsFollowTheSwitchedWorkspace(t *testing.T) {
	f := newSetupFixture(t, servertest.Options{})
	f.init(t, nil)
	other := filepath.Join(f.Root, "other")
	replaceFixtureFile(t, filepath.Join(other, ".guildbotics", "config", "team", "project.yml"), "language: en\n")
	first := f.Workspace()
	for root, traceID := range map[string]string{first: "first-trace", other: "other-trace"} {
		observability.NewRecorder(nil).Diagnostics(root).Record(map[string]any{
			"kind": "event", "type": "command.finished", "trace_id": traceID, "timestamp": "2026-11-01T12:00:04Z",
			"source": "manual", "person_id": "alice", "command": "demo", "attributes": map[string]any{}, "payload": map[string]any{},
		})
	}
	check := func(present, absent string) {
		t.Helper()
		traces := f.result(t, "GET", "/diagnostics/traces?source=manual", nil, 200)
		rows := diagnosticRows(t, traces["traces"])
		if len(rows) != 1 || diagnosticFields(t, rows[0])["trace_id"] != present {
			t.Fatalf("traces %v", rows)
		}
		detail := f.result(t, "GET", "/diagnostics/traces/"+absent, nil, 200)
		if detail["summary"] != nil || len(diagnosticRows(t, detail["records"])) != 0 {
			t.Fatalf("detail %v", detail)
		}
	}
	check("first-trace", "other-trace")
	f.result(t, "POST", "/workspace", map[string]any{"workspace_dir": other}, 200)
	check("other-trace", "first-trace")
}

func TestDiagnosticTracesFilterBeforeLimitAndPreserveTraceStatus(t *testing.T) {
	f := newSetupFixture(t, servertest.Options{})
	second := 0
	record := func(store observability.Diagnostics, rows ...[3]string) {
		for _, row := range rows {
			second++
			store.Record(map[string]any{
				"kind": "event", "type": row[1], "trace_id": row[0], "timestamp": time.Date(2026, 11, 1, 12, 0, second, 0, time.UTC).Format(time.RFC3339),
				"source": "manual", "command": row[2], "attributes": map[string]any{"run.entry": "command"}, "payload": map[string]any{},
			})
		}
	}
	// The first server ends without ending its session or its runs.
	for _, rows := range [][][3]string{
		{{"resumed", "command.started", "demo"}, {"former", "command.started", "demo"}},
		{{"resumed", "command.started", "demo"}, {"older", "command.started", "demo"}, {"newer", "command.started", "demo"},
			{"newer", "command.finished", "demo"}, {"assistant", "command.started", "demos"},
			// A later notice about the stopped run does not start it again.
			{"former", "target.recorded", "demo"}},
	} {
		store := observability.NewRecorder(nil).Diagnostics(f.Workspace())
		if err := store.StartSystemSession("instance"); err != nil {
			t.Fatal(err)
		}
		record(store, rows...)
	}
	path := "/diagnostics/traces?source=manual&attr_key=run.entry&attr_value=command&command=demo"
	traces := func(query string) []any {
		return diagnosticRows(t, f.result(t, "GET", path+query, nil, 200)["traces"])
	}
	if diagnosticFields(t, traces("&limit=1")[0])["trace_id"] != "newer" {
		t.Fatal("limit did not select the most recent matching trace")
	}
	for query, wanted := range map[string][][2]string{
		"":                     {{"newer", "success"}, {"older", "running"}, {"former", "interrupted"}, {"resumed", "running"}},
		"&prefer_running=true": {{"older", "running"}, {"resumed", "running"}, {"newer", "success"}, {"former", "interrupted"}},
	} {
		listed := traces(query)
		if len(listed) != len(wanted) {
			t.Fatalf("traces %q %v", query, listed)
		}
		for i, want := range wanted {
			got := diagnosticFields(t, listed[i])
			detail := diagnosticFields(t, f.result(t, "GET", "/diagnostics/traces/"+want[0], nil, 200)["summary"])
			if got["trace_id"] != want[0] || got["status"] != want[1] || detail["status"] != want[1] {
				t.Errorf("trace %d of %q = %v, detail %v", i, query, got, detail)
			}
		}
	}
	for _, bad := range []string{"limit=0", "limit=1001", "limit=x", "prefer_running=1", "limit=1&limit=2"} {
		i := f.result(t, "GET", "/diagnostics/traces?"+bad, nil, 422)
		wantConfigCode(t, i, "validation_error")
	}
}

func TestDiagnosticGlobalAndMemoryUseTheirOwnRecordSources(t *testing.T) {
	f := newSetupFixture(t, servertest.Options{})
	store := observability.NewRecorder(nil).Diagnostics(f.Workspace())
	if err := store.StartSystemSession("instance"); err != nil {
		t.Fatal(err)
	}
	store.Record(map[string]any{"kind": "log", "level": "INFO", "message": "global log", "timestamp": "2026-11-01T12:00:00Z"})
	store.Record(map[string]any{"kind": "log", "level": "INFO", "message": "scoped log", "trace_id": "scoped", "timestamp": "2026-11-01T12:00:01Z"})
	body := f.request(t, "GET", "/diagnostics/global", nil, 200).Body
	if !bytes.Contains(body, []byte("global log")) || bytes.Contains(body, []byte("scoped log")) {
		t.Fatalf("global records %s", body)
	}
	root := filepath.Join(f.Workspace(), ".guildbotics", "state", "documents")
	replaceFixtureFile(t, filepath.Join(root, "team", "doc", "body.md"), strings.Repeat("あ", 801))
	replaceFixtureFile(t, filepath.Join(root, "memory_events", "2026-11-01.jsonl"),
		"invalid\n"+
			`{"kind":"memory","type":"memory.record","timestamp":"2026-11-01T10:00:00Z","trace_id":"scope","person_id":"alice","attributes":{"memory.doc_id":"doc","memory.path":"documents/team/doc","memory.action":"record"},"payload":{"title":"Memory heading","source":[{"kind":"ticket","url":"local://tickets/one"}],"query_keywords":["Api"],"result_count":2}}`+"\n"+
			`{"kind":"memory","type":"memory.record","timestamp":"2026-11-01T11:00:00Z","trace_id":"scope","person_id":"alice","attributes":{"memory.doc_id":"bad","memory.path":"documents/team/../outside","memory.action":"record"},"payload":{"title":"Other"}}`+"\n")
	query := "/diagnostics/memory-events?person_id=alice&doc_id=doc&action=record&trace_id=scope&source=TICKET&q=HEADING&since=2026-11-01T10%3A00%3A00Z&until=2026-11-01T10%3A00%3A00Z"
	memory := f.result(t, "GET", query, nil, 200)
	row := diagnosticRow(t, memory["events"], "doc_id", "doc")
	if memory["event_count"] != float64(1) || row["body_preview"] != strings.Repeat("あ", 800) || row["result_count"] != float64(2) {
		t.Fatalf("memory event: %v", row)
	}
	bad := f.result(t, "GET", "/diagnostics/memory-events?doc_id=bad", nil, 200)
	if diagnosticRow(t, bad["events"], "doc_id", "bad")["body_preview"] != "" {
		t.Fatal("invalid document path had a preview")
	}
}

func TestDiagnosticRunFilesWaitForCompletionAndNeverFollowLinks(t *testing.T) {
	f := newSetupFixture(t, servertest.Options{})
	id := strings.Repeat("a", 32)
	lease, err := environment.PrepareRunFiles(f.Data(), id)
	if err != nil {
		t.Fatal(err)
	}
	held := true
	t.Cleanup(func() {
		if held {
			lease.Release()
		}
	})
	replaceFixtureFile(t, filepath.Join(lease.Path, "one", "report.txt"), "report")
	secret := filepath.Join(f.Root, "outside")
	replaceFixtureFile(t, secret, "outside")
	linked := os.Symlink(secret, filepath.Join(lease.Path, "linked.txt")) == nil &&
		os.Symlink(filepath.Join("one", "report.txt"), filepath.Join(lease.Path, "alias.txt")) == nil &&
		os.Symlink(f.Root, filepath.Join(lease.Path, "elsewhere")) == nil
	path, ended := "/diagnostics/traces/"+id, time.Now().Add(-7*24*time.Hour-time.Minute)
	if files := f.result(t, "GET", path+"/files", nil, 200); files["pending"] != true || len(diagnosticRows(t, files["files"])) != 0 {
		t.Fatalf("pending files %v", files)
	}
	f.request(t, "GET", path+"/file?path=one/report.txt", nil, 404)
	// The week starts when the run ends, however long it took.
	if err := os.Chtimes(filepath.Join(filepath.Dir(lease.Path), "lease"), ended, ended); err != nil {
		t.Fatal(err)
	}
	lease.Release()
	held = false
	if files := f.result(t, "GET", path+"/files", nil, 200); files["pending"] != false || !reflect.DeepEqual(files["files"], []any{"one/report.txt"}) {
		t.Fatalf("completed files %v", files)
	}
	good := f.request(t, "GET", path+"/file?path=one/report.txt", nil, 200)
	if string(good.Body) != "report" || good.Header.Get("Content-Disposition") != "attachment" || good.Header.Get("Content-Type") != "application/octet-stream" {
		t.Fatalf("download %v %s", good.Header, good.Body)
	}
	for _, name := range []string{"../outside", "/outside", "one/../outside"} {
		f.request(t, "GET", path+"/file?path="+url.QueryEscape(name), nil, 404)
	}
	if linked {
		for _, name := range []string{"linked.txt", "alias.txt", "elsewhere/outside"} {
			f.request(t, "GET", path+"/file?path="+url.QueryEscape(name), nil, 404)
		}
	}
	// Nor does what is no run's ID lead to a directory like a run's: this one
	// is outside the runs' files on Windows. No route takes an escaped slash.
	elsewhere := filepath.Join(f.Data(), "run", "files", `..\elsewhere`)
	replaceFixtureFile(t, filepath.Join(elsewhere, "lease"), "")
	replaceFixtureFile(t, filepath.Join(elsewhere, "work", "report.txt"), "outside")
	f.request(t, "GET", `/diagnostics/traces/..%5Celsewhere/file?path=report.txt`, nil, 404)
	// A run's files are kept for a week.
	if err := os.Chtimes(filepath.Join(filepath.Dir(lease.Path), "lease"), ended, ended); err != nil {
		t.Fatal(err)
	}
	f.request(t, "GET", path+"/file?path=one/report.txt", nil, 404)
}

func TestDiagnosticDebugFlagsAreDeviceLocalAndChangeWithWorkspace(t *testing.T) {
	f := newSetupFixture(t, servertest.Options{})
	f.init(t, nil)
	path := filepath.Join(f.Workspace(), ".guildbotics", "local", "debug.env")
	replaceFixtureFile(t, path, "LOG_LEVEL=WARNING\nAGNO_DEBUG=false\n")
	debug := f.result(t, "GET", "/runtime/debug", nil, 200)
	if debug["log_level"] != "WARNING" || debug["agno_debug"] != false {
		t.Fatal(debug)
	}
	for _, enabled := range []bool{true, false} {
		debug = f.result(t, "PUT", "/runtime/debug", map[string]any{"enabled": enabled}, 200)
		level := "INFO"
		if enabled {
			level = "DEBUG"
		}
		if debug["enabled"] != enabled || debug["agno_debug"] != enabled || debug["log_level"] != level ||
			string(fileBytes(t, path)) != "LOG_LEVEL="+level+"\nAGNO_DEBUG="+string(must(json.Marshal(enabled)))+"\n" {
			t.Fatalf("updated debug %v", debug)
		}
	}
	other := filepath.Join(f.Root, "other")
	replaceFixtureFile(t, filepath.Join(other, ".guildbotics", "local", "debug.env"), "LOG_LEVEL=TRACE\nAGNO_DEBUG=true\n")
	f.result(t, "POST", "/workspace", map[string]any{"workspace_dir": other}, 200)
	if debug = f.result(t, "GET", "/runtime/debug", nil, 200); debug["log_level"] != "TRACE" || debug["enabled"] != true {
		t.Fatal(debug)
	}
}

// The server's log is read on the diagnostics screen, a message of a trace
// under that trace alone, from the level the debug setting names.
func TestTheServerLogIsReadAtTheLevelTheDebugSettingNames(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{})
	f.API.StartSystemSession()
	trace := observability.OpenTrace(f.API.DiagnosticRecords(), "diagnostics").Command("diagnostics").Person("alice")
	ctx := observability.WithTrace(t.Context(), trace)
	f.result(t, "PUT", "/runtime/debug", map[string]any{"enabled": false}, 200)
	f.API.Logger().Info("system message")
	f.API.Logger().DebugContext(ctx, "filtered message")
	f.API.Logger().WarnContext(ctx, "trace message")
	f.result(t, "PUT", "/runtime/debug", map[string]any{"enabled": true}, 200)
	f.API.Logger().DebugContext(ctx, "debug message")
	global := f.request(t, "GET", "/diagnostics/global", nil, 200).Body
	if !bytes.Contains(global, []byte("system message")) || bytes.Contains(global, []byte("trace message")) {
		t.Errorf("global records %s", global)
	}
	var got [][2]any
	for _, row := range diagnosticTrace(t, f.Fixture, trace.ID()) {
		got = append(got, [2]any{row["level"], row["message"]})
		if row["person_id"] != "alice" || row["command"] != "diagnostics" {
			t.Errorf("record %v", row)
		}
	}
	if want := [][2]any{{"WARNING", "trace message"}, {"DEBUG", "debug message"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("trace records %v, want %v", got, want)
	}
}

type cliLimit struct{ tool, model, at, reset string }

func seedCLILimits(t *testing.T, f *servertest.Fixture, at string, limits map[string]cliLimit) {
	t.Helper()
	root := f.Workspace()
	runs := observability.OpenRunStore(root)
	writes := base.NewSharedWrites(filepath.Join(f.Root, "identity"), root)
	mask := observability.Redactor{}
	err := writes.Transaction(func(w *base.Writer) error {
		for id, attrs := range limits {
			run := observability.RunRecord{RunID: id, WorkKind: "manual", ExecutionMode: observability.UserInitiated,
				MemberID: "mira", DeviceID: "device", Source: "manual", StartedAt: at, Status: observability.Running}
			if _, err := runs.Start(w, run, mask); err != nil {
				return err
			}
			if _, err := runs.Append(w, run, map[string]any{"kind": "evidence", "evidence_type": "cli_rate_limited", "payload": map[string]any{"tool": attrs.tool, "model": attrs.model, "retry_after_at": attrs.reset}}, attrs.at, mask); err != nil {
				return err
			}
			if _, err := runs.Finish(w, id, observability.RunFinish{State: observability.Failed, Now: attrs.at}, mask); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestMemberStatusSharesTicketLimitsUntilUsageRecovers(t *testing.T) {
	now := time.Date(2026, 9, 29, 10, 0, 0, 0, time.UTC)
	entered := make(chan string, 1)
	guest := envtest.Guest(func(ctx context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
		facts, err := envtest.Facts(e)
		if err == nil && facts.WorkKind == "ticket" {
			entered <- facts.WorkIdentity
			err = hostMember(ctx, e, "Done.", "task", "complete", "--status", "done")
		}
		return wire.CommandReplyJson{}, err
	})
	f := newSetupFixture(t, servertest.Options{Now: func() time.Time { return now }, Guest: guest})
	f.init(t, nil)
	for _, id := range []string{"mira", "sky"} {
		f.add(t, agentSetup(id))
	}
	replaceFixtureFile(t, filepath.Join(f.config(), "team/members/sky/intelligences/cli_agent_mapping.yml"), "default: cli_agents/claude/default.yml\n")
	runFixtureIn(t, f.Fixture, f.pkg)
	server, path := patrolFixture(t, f.Fixture)
	setRoutine(t, f.Fixture, patrol, 3)
	ticket := readyFixtureTicket(t, server, path, "Wait for usage")
	future := now.Add(8 * time.Minute).Format(time.RFC3339)
	at := now.Add(-48 * time.Hour).Format(time.RFC3339)
	seedCLILimits(t, f.Fixture, at, map[string]cliLimit{
		"stopped": {tool: "codex", at: at, reset: future},
		"unknown": {tool: "claude", at: now.Add(-time.Minute).Format(time.RFC3339)},
		"old":     {at: at, reset: future},
	})
	check := func(want map[string]any) {
		t.Helper()
		status := f.result(t, "GET", "/members/status", nil, 200)
		if limits := diagnosticFields(t, status["rate_limits"]); !reflect.DeepEqual(limits, want) {
			t.Fatalf("limits %v want %v", limits, want)
		}
		for _, key := range []string{"active_works", "member_routines"} {
			diagnosticRows(t, status[key])
		}
	}
	known, unknown := map[string]any{"retry_after_at": future}, map[string]any{"retry_after_at": ""}
	mapping := filepath.Join(f.config(), "team/members/mira/intelligences/brain_mapping.yml")
	replaceFixtureFile(t, mapping, "agent: {kind: ai_cli, cli_agent: gone}\n")
	check(map[string]any{member: known, "sky": unknown})
	if err := os.Remove(mapping); err != nil {
		t.Fatal(err)
	}
	check(map[string]any{"mira": known, member: known, "sky": unknown})
	_, answers := usageProbes(t, f, "codex")
	answers["codex"] <- "fixture"
	readUsage(t, f, "codex", "?refresh=true")
	check(map[string]any{"sky": unknown})
	// A stale reading and an exhausted model window both leave the stop
	// in place. One newer clear reading on either machine releases it.
	readers := []environment.ClaudeMachine{
		{Machine: environment.HubMachine, State: environment.ClaudeReady, Usage: &base.ClaudeUsage{CheckedAt: now, Windows: []base.ClaudeWindow{{Window: "week", UsedPercent: 20}, {Window: "Opus", UsedPercent: 100}}}},
		{Machine: "remote", State: environment.ClaudeReady, Usage: &base.ClaudeUsage{CheckedAt: now.Add(-2 * time.Minute), Windows: []base.ClaudeWindow{{Window: "week", UsedPercent: 30}}}},
	}
	f.API.SetDiagnosticToolService(&toollogin.Service{ClaudeMachines: func(bool) ([]environment.ClaudeMachine, error) { return readers, nil }})
	readUsage(t, f, "claude", "")
	check(map[string]any{"sky": unknown})
	readers[1].Usage.CheckedAt = now
	readUsage(t, f, "claude", "")
	check(map[string]any{})
	f.RunService(t)
	select {
	case got := <-entered:
		if got != ticket {
			t.Fatal(got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("patrol did not start after usage recovered")
	}
	stopScheduler(t, f.Fixture, false)
}

func TestWorkspaceSelectionRecoversRunsAndSkipsAnUnreadableHistoryRecord(t *testing.T) {
	f := newSetupFixture(t, servertest.Options{})
	f.init(t, nil)
	other := filepath.Join(f.Root, "other")
	runPath := filepath.Join(other, ".guildbotics", "state", "task-runs")
	replaceFixtureFile(t, filepath.Join(runPath, "broken", "result.json"), "broken")
	for id, evidence := range map[string]string{"active": `[{"recorded_at":"2026-11-01T00:01:00Z"}]`, "empty": "[]"} {
		replaceFixtureFile(t, filepath.Join(runPath, id, "result.json"), `{"run_id":"`+id+`","work_kind":"ticket","execution_mode":"autonomous",
			"member_id":"alice","device_id":"device","source":"routine","started_at":"2026-11-01T00:00:00Z","status":"running","provider_evidence":`+evidence+`}`)
	}
	selected := f.result(t, "POST", "/workspace", map[string]any{"workspace_dir": other}, 200)
	if selected["workspace"] != other {
		t.Fatal(selected)
	}
	runs := observability.OpenRunStore(other)
	for id, expected := range map[string]string{"active": "2026-11-01T00:01:00+00:00", "empty": "2026-11-01T00:00:00+00:00"} {
		read, err := runs.Read(id)
		if err != nil || read == nil || read.Status != observability.Interrupted || read.FinishedAt == nil || *read.FinishedAt != expected {
			t.Fatalf("%s %v (%v)", id, read, err)
		}
	}
	if string(fileBytes(t, filepath.Join(runPath, "broken", "result.json"))) != "broken" {
		t.Fatal("unreadable history was rewritten")
	}
}

func TestDiagnosticTraceListAndDetailKeepLocalizedTitleAndLatestRunner(t *testing.T) {
	f := newSetupFixture(t, servertest.Options{})
	store := observability.NewRecorder(nil).Diagnostics(f.Workspace())
	attrs := map[string]any{"chat.provider": "slack"}
	store.Record(map[string]any{"kind": "event", "type": "command.started", "trace_id": "running", "source": "routine",
		"person_id": "alice", "command": "chat", "attributes": attrs, "payload": map[string]any{}, "timestamp": "2026-11-01T12:00:00Z"})
	runs := observability.OpenRunStore(f.Workspace())
	writes := base.NewSharedWrites(filepath.Join(f.Root, "identity"), f.Workspace())
	mask := observability.Redactor{}
	if err := writes.Transaction(func(w *base.Writer) error {
		_, err := runs.Start(w, observability.RunRecord{RunID: "running", WorkKind: "ticket", ExecutionMode: observability.Autonomous,
			MemberID: "alice", DeviceID: "device", Source: "routine", Status: observability.Running, StartedAt: "2026-11-01T12:00:00Z"}, mask)
		if err != nil {
			return err
		}
		return runs.RecordRunner(w, "running", "hub-runner", true)
	}); err != nil {
		t.Fatal(err)
	}
	check := func(name any) {
		t.Helper()
		for _, lang := range []string{"en", "ja"} {
			headers := []string{"X-GuildBotics-Language", lang}
			list := f.request(t, "GET", "/diagnostics/traces?source=routine", nil, 200, headers...).JSON(t)
			detail := f.request(t, "GET", "/diagnostics/traces/running", nil, 200, headers...).JSON(t)
			for _, summary := range []map[string]any{diagnosticRow(t, list["traces"], "trace_id", "running"), diagnosticFields(t, detail["summary"])} {
				if summary["runner"] != name || summary["title"] != base.T(lang, "observability.trace_title.chat_trigger", "provider", "Slack") {
					t.Fatal(summary)
				}
			}
		}
	}
	check("hub-runner")
	if err := writes.Transaction(func(w *base.Writer) error {
		rec, err := runs.Finish(w, "running", observability.RunFinish{State: observability.Deferred, Now: "2026-11-01T12:01:00Z"}, mask)
		if err != nil {
			return err
		}
		rec.StartedAt = "2026-11-01T12:02:00Z"
		_, err = runs.Start(w, *rec, mask)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	check(nil)
	if err := writes.Transaction(func(w *base.Writer) error { return runs.RecordRunner(w, "running", "linux-runner", false) }); err != nil {
		t.Fatal(err)
	}
	check("linux-runner")
}

func TestDiagnosticsServiceSourceCombinationsPublishEachTransitionOnce(t *testing.T) {
	for _, sources := range [][3]bool{{true, false, false}, {false, true, false}, {false, false, true}, {true, true, true}} {
		name := fmt.Sprint(sources)
		t.Run(name, func(t *testing.T) {
			f := newSetupFixture(t, servertest.Options{})
			f.init(t, nil)
			f.add(t, agentSetup("alice"))
			f.API.StartSystemSession()
			t.Cleanup(func() { f.API.StopService(true, false) })
			f.result(t, "PATCH", "/service/settings", map[string]any{"scheduled": sources[0], "routine": sources[1], "event_queue": sources[2]}, 200)
			for range 2 {
				view := diagnosticFields(t, f.result(t, "POST", "/scheduler/start", nil, 200)["scheduler"])
				if view["running"] != true || view["scheduled_source_enabled"] != sources[0] ||
					view["routine_source_enabled"] != sources[1] || view["event_queue_source_enabled"] != sources[2] {
					t.Fatal(view)
				}
			}
			for _, body := range []any{nil, map[string]any{"force": false}, map[string]any{"force": true}} {
				view := diagnosticFields(t, f.result(t, "POST", "/scheduler/stop", body, 200)["scheduler"])
				if view["running"] != false {
					t.Fatal(view)
				}
			}
			global := f.result(t, "GET", "/diagnostics/global", nil, 200)
			count := map[string]int{}
			for _, raw := range diagnosticRows(t, global["records"]) {
				event := diagnosticFields(t, raw)
				if name, ok := event["type"].(string); ok {
					count[name]++
				}
			}
			for _, name := range []string{"scheduler.starting", "scheduler.running", "scheduler.stopping", "scheduler.stopped"} {
				if count[name] != 1 {
					t.Fatalf("%s announced %d times", name, count[name])
				}
			}
			if (count["events.starting"] == 1) != sources[2] {
				t.Fatal(count)
			}
			if health := f.result(t, "GET", "/health", nil, 200); health["status"] != "ok" {
				t.Fatal(health)
			}
		})
	}
}

func TestTeamFailureKeepsSecurityHeadersAndJSONAcrossPreflights(t *testing.T) {
	f := newSetupFixture(t, servertest.Options{})
	f.init(t, nil)
	replaceFixtureFile(t, filepath.Join(f.config(), "team", "project.yml"), "[invalid")
	response := f.request(t, "GET", "/team", nil, 500)
	if got := response.JSON(t); !reflect.DeepEqual(got, map[string]any{"code": "internal_error",
		"message": base.T("en", "app_api.errors.internal_error"), "context": map[string]any{"error_type": "RuntimeError"}}) {
		t.Fatal(got)
	}
	for key, value := range map[string]string{"X-Content-Type-Options": "nosniff", "Referrer-Policy": "no-referrer", "X-Frame-Options": "DENY"} {
		if response.Header.Get(key) != value {
			t.Fatal(response.Header)
		}
	}
	if response.Header.Get("Content-Security-Policy") == "" {
		t.Fatal(response.Header)
	}
	for _, origin := range []string{"tauri://localhost", "http://tauri.localhost", "http://localhost:1420", "http://localhost:9999"} {
		denied := f.request(t, "OPTIONS", "/team", nil, 403, "Origin", origin)
		wantConfigCode(t, denied.JSON(t), "origin_mismatch")
		for key := range denied.Header {
			if strings.HasPrefix(strings.ToLower(key), "access-control-") {
				t.Fatal(denied.Header)
			}
		}
	}
}

func TestOwnerNotes(t *testing.T) {
	f := newSetupFixture(t, servertest.Options{})
	root := filepath.Join(f.Workspace(), ".guildbotics", "state", "documents")
	body := strings.Repeat("あ", 810) + "end"
	seed := func(dir string) {
		replaceFixtureFile(t, filepath.Join(root, dir, "meta.yml"), "title: Release\ncreated_by: alex\nsource: [{url: /tickets/42}]\npinned: false\n")
		replaceFixtureFile(t, filepath.Join(root, dir, "body.md"), body)
	}
	seed("personal/alex/doc")
	for _, method := range []string{"GET", "POST"} {
		r := f.Do(t, f.Request(t, method, "/-/guildbotics/api/notes", nil))
		if r.Status != 401 {
			t.Fatalf("unauthorized %s: %d", method, r.Status)
		}
	}
	read := func() map[string]any {
		rows := diagnosticRows(t, f.result(t, "GET", "/notes", nil, 200)["notes"])
		if len(rows) != 1 {
			t.Fatal(rows)
		}
		row := diagnosticFields(t, rows[0])
		meta := diagnosticFields(t, row["meta"])
		if row["body"] != body || row["id"] != "doc" || meta["created_by"] != "alex" || diagnosticFields(t, diagnosticRows(t, meta["source"])[0])["url"] != "/tickets/42" {
			t.Fatal(row)
		}
		return row
	}
	change := func(n map[string]any, action string, status int) map[string]any {
		return f.result(t, "POST", "/notes", map[string]any{"owner": n["owner"], "id": n["id"], "revision": n["revision"], "action": action}, status)
	}
	stale := func(n map[string]any, actions ...string) {
		t.Helper()
		for _, action := range actions {
			got := change(n, action, 409)
			if got["code"] != "note_conflict" || got["message"] != base.T("en", "cli.member.memory_stale") {
				t.Fatalf("%s: %v", action, got)
			}
		}
	}
	first := read()
	change(first, "archive", 200)
	stale(first, "pin", "unpin", "archive", "promote")
	if read()["archived"] != true {
		t.Fatal("not archived")
	}
	personalArchive := read()
	change(personalArchive, "restore", 200)
	stale(personalArchive, "restore")
	if n := read(); n["owner"] != "alex" || diagnosticFields(t, n["meta"])["pinned"] != false {
		t.Fatal(n)
	}
	change(read(), "pin", 200)
	stale(first, "promote")
	personal := read()
	change(personal, "promote", 200)
	stale(personal, "unpin")
	change(read(), "archive", 200)
	archived := read()
	if err := os.Mkdir(filepath.Join(root, "team/doc"), 0700); err != nil {
		t.Fatal(err)
	}
	if n := read(); n["restore_conflict"] != true || n["archived"] != true {
		t.Fatal(n)
	}
	change(archived, "restore", 409)
	if err := os.RemoveAll(filepath.Join(root, "team", "doc")); err != nil {
		t.Fatal(err)
	}
	change(read(), "restore", 200)
	if n := read(); n["owner"] != "" || n["archived"] != false || diagnosticFields(t, n["meta"])["pinned"] != true {
		t.Fatal(n)
	}
	events := f.result(t, "GET", "/diagnostics/memory-events?person_id=owner&doc_id=doc", nil, 200)
	if events["event_count"] != float64(6) {
		t.Fatal(events)
	}
	change(read(), "unpin", 200)
	replaceFixtureFile(t, filepath.Join(root, "team/doc/meta.yml"), "kind: policy\n")
	change(diagnosticRow(t, f.result(t, "GET", "/notes", nil, 200)["notes"], "id", "doc"), "archive", 409)
	replaceFixtureFile(t, filepath.Join(root, "team/doc/meta.yml"), "[")
	result := f.result(t, "GET", "/notes", nil, 200)
	if len(diagnosticRows(t, result["notes"])) != 0 || !reflect.DeepEqual(result["warnings"], map[string]any{"metadata": float64(1)}) {
		t.Fatal(result)
	}
	seed("team/good")
	seed("team/bad-title")
	replaceFixtureFile(t, filepath.Join(root, "team/bad-title/meta.yml"), "title: {invalid: value}")
	seed("team/bad-text")
	replaceFixtureFile(t, filepath.Join(root, "team/bad-text/body.md"), "\xff")
	seed("personal/alex/archived/good")
	for _, dir := range []string{"team/archived/bad", "personal/alex/bad", "personal/alex/archived/bad"} {
		replaceFixtureFile(t, filepath.Join(root, dir, "meta.yml"), "title: hidden")
	}
	result = f.result(t, "GET", "/notes", nil, 200)
	if len(diagnosticRows(t, result["notes"])) != 2 || !reflect.DeepEqual(result["warnings"], map[string]any{"metadata": float64(2), "missing": float64(3), "unreadable": float64(1)}) {
		t.Fatal(result)
	}
	if diagnosticRow(t, result["notes"], "owner", "alex")["restore_conflict"] == true {
		t.Fatal("another owner's note cannot block restore")
	}
	// Windows reports a file in the place of a folder as missing.
	if runtime.GOOS != "windows" {
		replaceFixtureFile(t, filepath.Join(root, "personal/blair/archived"), "invalid folder")
		f.request(t, "GET", "/notes", nil, 500)
	}
}
