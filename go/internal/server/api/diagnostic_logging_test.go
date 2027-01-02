package api

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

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
