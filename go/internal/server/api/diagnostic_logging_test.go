package api

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/observability"
)

func TestDiagnosticLogRecordsGlobalAndScopedMessagesAndReloadsLevel(t *testing.T) {
	root := t.TempDir()
	a := New(Options{Workspace: root, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), InstanceID: "test"})
	a.logFilter = diagnosticFilter{}
	a.diagnosticLevel.Store(int64(slog.LevelInfo))
	a.StartSystemSession()
	trace := observability.OpenTrace(a.recorder.Diagnostics(root), "diagnostics").Command("diagnostics").Person("alice")
	ctx := observability.WithTrace(t.Context(), trace)
	a.Logger().Info("system message")
	a.Logger().DebugContext(ctx, "filtered message")
	a.Logger().WarnContext(ctx, "trace message", "ignored", "metadata")
	a.diagnosticLevel.Store(int64(slog.LevelDebug))
	a.Logger().DebugContext(ctx, "debug message")
	global, err := a.recorder.Diagnostics(root).LatestSystemRecords(200)
	if err != nil {
		t.Fatal(err)
	}
	if text := diagnosticJSON(global); !strings.Contains(text, "system message") || strings.Contains(text, "trace message") {
		t.Fatal(text)
	}
	raw, err := a.recorder.Diagnostics(root).TraceDetail(trace.ID(), nil)
	if err != nil {
		t.Fatal(err)
	}
	rows := diagnosticArray(jsonObject(raw)["records"])
	if len(rows) != 2 {
		t.Fatal(rows)
	}
	for i, message := range []string{"trace message", "debug message"} {
		row := jsonObject(rows[i])
		if row["message"] != message || row["trace_id"] != trace.ID() || row["person_id"] != "alice" || row["command"] != "diagnostics" {
			t.Fatal(row)
		}
	}
	if jsonObject(rows[0])["level"] != "WARNING" || jsonObject(rows[1])["level"] != "DEBUG" {
		t.Fatal(rows)
	}
}

func TestDiagnosticLogExplicitTargetFilterSurvivesWorkspaceDebugReload(t *testing.T) {
	filter := parseDiagnosticFilter("warn,guildbotics/go/internal/server/api=debug")
	pc, _, _, _ := runtime.Caller(0)
	same := slog.NewRecord(time.Time{}, slog.LevelDebug, "test", pc)
	other := slog.NewRecord(time.Time{}, slog.LevelInfo, "test", 0)
	for _, level := range []slog.Level{slog.LevelInfo, slog.LevelDebug, slog.LevelError} {
		if !filter.permits(same, level) || filter.permits(other, level) {
			t.Fatal("explicit filter changed with workspace level")
		}
	}
	invalid := parseDiagnosticFilter("info,garbage")
	if invalid.minimum(slog.LevelDebug) != slog.LevelDebug {
		t.Fatal("invalid value displaced the workspace filter")
	}
}

func TestDiagnosticLogWriteFailureUsesTheUnwrappedLogger(t *testing.T) {
	root := t.TempDir()
	a := New(Options{Workspace: root})
	a.logFilter = diagnosticFilter{}
	a.StartSystemSession()
	dir := filepath.Join(root, ".guildbotics", "local", "run", "sessions")
	if err := os.Rename(dir, dir+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, []byte("blocked"), 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.Logger().Warn("the write fails")
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a diagnostic log failure re-entered the recorder")
	}
}

func TestDiagnosticMaintenancePrunesDeviceAndWorkspaceRecords(t *testing.T) {
	root := t.TempDir()
	data := filepath.Join(t.TempDir(), "data")
	now := time.Now()
	a := New(Options{Workspace: root, Data: data, Now: func() time.Time { return now }})
	a.StartSystemSession()
	run := filepath.Join(root, ".guildbotics", "local", "run")
	old := filepath.Join(run, "sessions", "old.jsonl")
	if err := os.WriteFile(old, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	at := now.Add(-31 * 24 * time.Hour)
	if err := os.Chtimes(old, at, at); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	a.MaintainDiagnostics(ctx)
	if _, err := os.Stat(old); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old transcript: %v", err)
	}
	for _, path := range []string{filepath.Join(run, "diagnostics.jsonl"), run} {
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
	}
	if _, active := a.recorder.Diagnostics(root).SystemTraceID(); !active {
		t.Fatal("active session was pruned")
	}
}

func TestCancelledDiagnosticDoesNotClaimCompletion(t *testing.T) {
	store := observability.NewRecorder(nil).Diagnostics(t.TempDir())
	trace := observability.OpenTrace(store, "diagnostics").Command("diagnostics")
	ctx, cancel := context.WithCancel(t.Context())
	result := map[string]any{"ok": true}
	finish := trace.DiagnosticTerminal(ctx, &result, "cancelled")
	cancel()
	finish()
	detail, err := store.TraceDetail(trace.ID(), nil)
	if err != nil {
		t.Fatal(err)
	}
	row := jsonObject(detail)
	records := diagnosticArray(row["records"])
	if len(records) != 1 || jsonObject(row["summary"])["status"] != "failed" {
		t.Fatal(row)
	}
	event := jsonObject(records[0])
	if event["type"] != "command.failed" || jsonObject(event["payload"])["error_type"] != "CancelledError" {
		t.Fatal(event)
	}
	alerts := func() []any {
		alerts, err := observability.ListSystemAlerts(store, nil, nil, "")
		if err != nil {
			t.Fatal(err)
		}
		return alerts
	}
	if got := alerts(); len(got) != 0 {
		t.Fatalf("cancelled diagnostic raised an alert: %v", got)
	}
	failed := observability.OpenTrace(store, "diagnostics").Command("diagnostics")
	var incomplete map[string]any
	failed.DiagnosticTerminal(t.Context(), &incomplete, "cancelled")()
	if got := alerts(); len(got) != 1 || jsonObject(got[0])["trace_id"] != failed.ID() {
		t.Fatalf("missing diagnostic failure: %v", got)
	}
}

func TestCLIDiagnosticExitDetailsAreBoundedAndPreferStderr(t *testing.T) {
	for _, c := range [][3]string{{"", "login required", "stderr: login required"}, {"output", "", "stdout: output"}, {"", "", "No stderr was returned."}} {
		row := cliDiagnosticOutcome("en", "alice", c[0], c[1], 2)
		if row.Status != "error" || row.Context["returncode"] != int64(2) || row.Context["stdout"] != c[0] ||
			row.Context["stderr"] != c[1] || !strings.Contains(row.Message, c[2]) {
			t.Fatal(row)
		}
	}
	row := cliDiagnosticOutcome("en", "alice", "", strings.Repeat("あ", 1001), 2)
	if row.Context["stderr"] != strings.Repeat("あ", 1000)+"..." {
		t.Fatal("long stderr not truncated")
	}
}
