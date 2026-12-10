package observability

// The activity facts' own reads and recovery writes
// (crates/gb-observability/src/activity.rs tests).

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"guildbotics/go/internal/base"
)

func actMust(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// actWrites writes under an identity root of its own and the workspace.
func actWrites(root string) *base.SharedWrites {
	return base.NewSharedWrites(filepath.Join(root, "identity"), root)
}

func actAt(t *testing.T, s string) time.Time {
	t.Helper()
	at, err := base.ParseRFC3339(s)
	actMust(t, err)
	return at
}

// actRecordOnce records event once in its own transaction, and answers
// whether it was written.
func actRecordOnce(t *testing.T, writes *base.SharedWrites, store ActivityEvents, event any, redactor Redactor) (bool, error) {
	t.Helper()
	var written bool
	err := writes.Transaction(func(w *base.Writer) error {
		var err error
		written, err = store.RecordOnce(w, event, redactor)
		return err
	})
	return written, err
}

// Only the domain events are shared as activity; device health and
// lifecycle events stay local.
func TestDomainAllowlistKeepsDeviceHealthAndLifecycleLocal(t *testing.T) {
	for _, kind := range DomainEventTypes {
		if !IsDomainActivityEvent(kind) {
			t.Fatal(kind)
		}
	}
	for _, kind := range []string{
		"review_limit.started", "review_limit.finished", "review_limit.failed", "review_limit.deferred",
		"command.started", "command.finished", "member.command.started", "member.command.failed",
		"span.finished", "session.pointer", "credential.failed", "diagnostics.completed",
		"verify.completed", "scheduler.worker.failed", "workflow.started", "github.debug",
	} {
		if IsDomainActivityEvent(kind) {
			t.Fatal(kind)
		}
	}
}

// A display window scans the months that exist, both bounded and calendar
// wide, and keeps the readable facts when an entry or the whole tree cannot
// be read.
func TestDisplayScansExistingMonthsForBoundedAndCalendarWideWindows(t *testing.T) {
	root := t.TempDir()
	store := OpenActivityEvents(root)
	actMust(t, actWrites(root).Transaction(func(w *base.Writer) error {
		for _, occurred := range []string{"2026-06-30T23:00:00Z", "2026-07-15T09:00:00Z", "2026-09-01T00:00:00Z", "2027-01-10T08:00:00Z"} {
			if _, err := store.Record(w, map[string]any{"type": "repository.push", "timestamp": occurred}, Redactor{}); err != nil {
				return err
			}
		}
		return nil
	}))
	start, end := actAt(t, "2026-07-01T00:00:00Z"), actAt(t, "2026-08-31T00:00:00Z")
	bounded, err := store.ListBetween(start, end)
	actMust(t, err)
	if len(bounded) != 1 || !eqStr(get(bounded[0], "occurred_at"), "2026-07-15T09:00:00Z") {
		t.Fatal(compact(bounded))
	}
	// chrono's DateTime<Utc>::MIN_UTC and MAX_UTC.
	all, err := store.ListBetween(time.Date(-262143, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Date(262142, 12, 31, 23, 59, 59, 999_999_999, time.UTC))
	actMust(t, err)
	if len(all) != 4 {
		t.Fatal(compact(all))
	}
	// Unreadable files do not discard other entries in their month.
	actMust(t, os.MkdirAll(filepath.Join(store.root, "2026/07/unreadable.json"), 0o755))
	actMust(t, os.WriteFile(filepath.Join(store.root, "2026/07/corrupt.json"), []byte("broken"), 0o644))
	again, err := store.ListBetween(start, end)
	actMust(t, err)
	if !equal(again, bounded) {
		t.Fatal(compact(again))
	}
	actMust(t, os.RemoveAll(store.root))
	actMust(t, os.WriteFile(store.root, []byte("not a directory"), 0o644))
	none, err := store.ListBetween(start, end)
	actMust(t, err)
	if len(none) != 0 {
		t.Fatal(compact(none))
	}
}

// A recovered terminal event is filed under its journal's date even when
// redaction masks the time it records.
func TestRecoveryPartitionUsesTheJournalDateEvenWhenRedacted(t *testing.T) {
	store := OpenActivityEvents(t.TempDir())
	event := map[string]any{"type": "workflow.completed", "trace_id": "run", "timestamp": "2026-10-31T23:59:00Z"}
	path, rendered, err := store.onceRecord(event, NewRedactor([]string{"2026-10-"}))
	actMust(t, err)
	if filepath.Dir(path) != filepath.Join(store.root, "2026/10") {
		t.Fatal(path)
	}
	if _, ok := timestamp(rendered, "occurred_at"); ok {
		t.Fatal(compact(rendered))
	}
}

// Recording an event once reads only its own stable location: a damaged or
// conflicting record there fails the write, unrelated damage does not, a
// restarted store sees the record, and another trace gets its own location.
func TestRecoveryDedupReadsOnlyTheStableTargetAndFailsClosedOnItsErrors(t *testing.T) {
	root := t.TempDir()
	store := OpenActivityEvents(root)
	writes := actWrites(root)
	redactor := NewRedactor([]string{"private-trace"})
	event := map[string]any{"type": "workflow.completed", "trace_id": "private-trace", "timestamp": "2026-10-31T23:59:00Z"}
	path, _, err := store.onceRecord(event, redactor)
	actMust(t, err)
	if filepath.Dir(path) != filepath.Join(store.root, "2026/10") {
		t.Fatal(path)
	}
	actMust(t, os.MkdirAll(filepath.Dir(path), 0o755))
	for _, contents := range []string{"invalid json", "{}", `{"kind":"other"}`} {
		actMust(t, os.WriteFile(path, []byte(contents), 0o644))
		if _, err := actRecordOnce(t, writes, store, event, redactor); err == nil {
			t.Fatal(contents)
		}
	}
	actMust(t, os.Remove(path))
	actMust(t, os.Mkdir(path, 0o755))
	if _, err := actRecordOnce(t, writes, store, event, redactor); err == nil {
		t.Fatal("a directory at the event's location was read as absent")
	}
	actMust(t, os.Remove(path))
	unrelated := filepath.Join(store.root, "2025/01/broken.json")
	actMust(t, os.MkdirAll(filepath.Dir(unrelated), 0o755))
	actMust(t, os.WriteFile(unrelated, []byte("broken"), 0o644))
	actMust(t, os.MkdirAll(filepath.Join(store.root, "2026/10/unreadable.json"), 0o755))
	if written, err := actRecordOnce(t, writes, store, event, redactor); err != nil || !written {
		t.Fatal(written, err)
	}
	restarted := OpenActivityEvents(root)
	if written, err := actRecordOnce(t, writes, restarted, event, redactor); err != nil || written {
		t.Fatal(written, err)
	}
	if existing, err := restarted.ExistingOnce(event, redactor); err != nil || existing == nil {
		t.Fatal(existing, err)
	}
	other := cloneObject(event)
	other["trace_id"] = "another-private-trace"
	if written, err := actRecordOnce(t, writes, store, other, redactor); err != nil || !written {
		t.Fatal(written, err)
	}
	otherPath, _, err := store.onceRecord(other, redactor)
	actMust(t, err)
	if path == otherPath {
		t.Fatal(path)
	}
}
