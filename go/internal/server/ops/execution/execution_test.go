package execution

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/observability"
)

func admission(t *testing.T, root, id, source string) Admission {
	t.Helper()
	return Admission{Workspace: root, Identity: root, Command: "fixture command", Key: Item(root, "sam", "ticket", "fixture-ticket"),
		Now: time.Now, Log: slog.New(slog.DiscardHandler),
		Record: observability.RunRecord{SchemaVersion: base.SharedRecordSchemaVersion, RunID: id, WorkKind: "ticket",
			WorkIdentity:  observability.WorkIdentity{"ticket_url": "fixture-ticket"},
			ExecutionMode: observability.Autonomous, MemberID: "sam", DeviceID: "device", Source: source,
			StartedAt: base.FormatRFC3339(time.Now().UTC()), Status: observability.Running}}
}

func TestBoundarySettlesCancellationBeforeReleasingItsWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root := t.TempDir()
		a := admission(t, root, "alpha", "routine")
		b := &Boundary{}
		b.Members([]string{"sam", "rowan"})
		entered, ended := make(chan struct{}), make(chan error, 1)
		go func() {
			ended <- b.Run(t.Context(), a, func(ctx context.Context) observability.RunState {
				close(entered)
				<-ctx.Done()
				return observability.Cancelled
			})
		}()
		<-entered
		other := admission(t, root, "beta", "scheduled")
		if err := b.Run(t.Context(), other, func(context.Context) observability.RunState {
			t.Error("the same work was admitted twice")
			return observability.Failed
		}); !errors.As(err, new(*WorkBusy)) {
			t.Fatal(err)
		}
		drained := b.Drain()
		select {
		case <-drained:
			t.Fatal("active execution was not tracked")
		default:
		}
		if err := b.Run(t.Context(), other, func(context.Context) observability.RunState {
			t.Error("work admitted while draining")
			return observability.Failed
		}); !errors.Is(err, ErrDraining) {
			t.Fatal(err)
		}
		b.Cancel()
		if err := <-ended; err != nil {
			t.Fatal(err)
		}
		<-drained
		store := observability.OpenRunStore(root)
		record, err := store.Read(a.Record.RunID)
		if err != nil || record == nil || record.Status != observability.Cancelled || record.FinishedAt == nil {
			t.Fatalf("%+v %v", record, err)
		}
		if b.TakeWake("sam") || !b.TakeWake("rowan") || b.TakeWake("rowan") {
			t.Fatal("wrong wake recipients")
		}
		b.Reopen(drained)
		if err := b.Run(t.Context(), other, func(context.Context) observability.RunState { return observability.Succeeded }); err != nil {
			t.Fatal(err)
		}
		if err := b.Run(t.Context(), admission(t, root, "gamma", "event_queue"), func(context.Context) observability.RunState {
			t.Error("completed work was repeated")
			return observability.Failed
		}); !errors.Is(err, ErrDuplicate) {
			t.Fatal(err)
		}
	})
}

func TestBoundarySettlesPanicsAndRecoversAbandonedRuns(t *testing.T) {
	root := t.TempDir()
	b := &Boundary{}
	a := admission(t, root, "panicked", "event_queue")
	func() {
		defer func() {
			if recover() != "synthetic panic" {
				t.Error("panic was lost")
			}
		}()
		_ = b.Run(t.Context(), a, func(context.Context) observability.RunState { panic("synthetic panic") })
	}()
	store := observability.OpenRunStore(root)
	record, err := store.Read(a.Record.RunID)
	if err != nil || record == nil || record.Status != observability.Failed || b.Busy() {
		t.Fatalf("%+v %v", record, err)
	}
	orphan := admission(t, root, "orphan", "routine")
	if err := base.NewSharedWrites(root, root).Transaction(func(w *base.Writer) error {
		_, err := store.Start(w, orphan.Record, orphan.Redactor)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := Recover(root, root); err != nil {
		t.Fatal(err)
	}
	recovered, err := store.Read(orphan.Record.RunID)
	if err != nil || recovered == nil || recovered.Status != observability.Interrupted || !recovered.LeftWorkUndone() {
		t.Fatalf("%+v %v", recovered, err)
	}
	if err := b.Run(t.Context(), admission(t, root, "next", "routine"), func(context.Context) observability.RunState {
		return observability.Succeeded
	}); err != nil {
		t.Fatal(err)
	}
}

func TestBoundaryAllowsManualWorkWhenTheRunStoreCannotBeWritten(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, ".guildbotics", "state")
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	b := &Boundary{}
	a := admission(t, root, "manual", "manual")
	a.Key = WorkKey{}
	ran := false
	if err := b.Run(t.Context(), a, func(context.Context) observability.RunState { ran = true; return observability.Succeeded }); err != nil || !ran {
		t.Fatalf("%v %v", ran, err)
	}
	if err := b.Run(t.Context(), admission(t, root, "routine", "routine"), func(context.Context) observability.RunState {
		t.Error("autonomous work proceeded without a durable admission")
		return observability.Failed
	}); err == nil {
		t.Fatal("run store error was ignored")
	}
}

func TestPublishedEventsKeepTraceCorrelationAndExplicitOverrides(t *testing.T) {
	root := t.TempDir()
	store := observability.NewRecorder(slog.New(slog.DiscardHandler)).Diagnostics(root)
	if err := store.StartSystemSession("fixture"); err != nil {
		t.Fatal(err)
	}
	trace := observability.OpenTrace(store, "manual").Person("sam").Attribute("same", "trace")
	var published []map[string]any
	bus := EventBus{Diagnostics: store, Now: time.Now, Announce: func(record map[string]any) { published = append(published, record) }}
	bus.Publish("fixture.started", map[string]any{"counter": 1}, Origin{Trace: &trace, Source: "scheduler", Attributes: map[string]any{"same": "explicit"}})
	bus.Publish("fixture.unbound", nil, Origin{})
	bus.Log("INFO", "test log", Origin{})
	first, second := published[0], published[1]
	if first["trace_id"] != trace.ID() || first["source"] != "scheduler" || first["person_id"] != "sam" ||
		first["attributes"].(map[string]any)["same"] != "explicit" || second["trace_id"] != nil || second["source"] != nil {
		t.Fatal(published)
	}
	disk, err := store.Event(trace.ID(), "fixture.started")
	if err != nil || disk["source"] != "scheduler" {
		t.Fatalf("%+v %v", disk, err)
	}
	id, _ := store.SystemTraceID()
	data, err := os.ReadFile(filepath.Join(root, ".guildbotics", "local", "run", "sessions", strings.TrimPrefix(id, "system:")+".jsonl"))
	if err != nil || !bytes.Contains(data, []byte(`"message":"test log"`)) {
		t.Fatalf("system log unavailable: %v", err)
	}
}

func TestDrainRefusesAnAdmissionWaitingForTheSharedWriteLock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root := t.TempDir()
		locked, release, unlocked := make(chan struct{}), make(chan struct{}), make(chan struct{})
		go func() {
			defer close(unlocked)
			if err := base.NewSharedWrites(root, root).Transaction(func(*base.Writer) error {
				close(locked)
				<-release
				return nil
			}); err != nil {
				t.Error(err)
			}
		}()
		<-locked
		b := &Boundary{}
		a := admission(t, root, "waiting", "routine")
		ended := make(chan error, 1)
		go func() {
			ended <- b.Run(t.Context(), a, func(context.Context) observability.RunState {
				t.Error("the drain did not prevent the command from running")
				return observability.Failed
			})
		}()
		synctest.Wait()
		drained := b.Drain()
		close(release)
		<-unlocked
		if err := <-ended; !errors.Is(err, ErrDraining) {
			t.Fatal(err)
		}
		<-drained
		record, err := observability.OpenRunStore(root).Read(a.Record.RunID)
		if err != nil || record != nil {
			t.Fatalf("drained work left a record: %+v %v", record, err)
		}
	})
}

func TestBoundaryMarksAuthoredPullWork(t *testing.T) {
	root := t.TempDir()
	b := &Boundary{}
	for _, reason := range []string{"pull_request_feedback", "pull_request_checks", "pull_request_review"} {
		a := admission(t, root, reason, "routine")
		a.Record.WorkIdentity = observability.WorkIdentity{"trigger_reason": reason, "pull_request_url": "fixture-pull"}
		a.Record.Attributes = map[string]string{"target.kind": "pull_request"}
		if err := b.Run(t.Context(), a, func(context.Context) observability.RunState {
			active := b.Active()
			if len(active) != 1 || active[0].Target["authored"] != (reason != "pull_request_review") {
				t.Errorf("%s: %v", reason, active)
			}
			return observability.Succeeded
		}); err != nil {
			t.Fatal(err)
		}
	}
}
