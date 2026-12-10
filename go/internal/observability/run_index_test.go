package observability

// The device's index of the task-run records narrows which records the
// reads open; the records still decide.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base"
)

// riTaskRun is a run of alice's ticket url, started at started.
func riTaskRun(t *testing.T, id, url, started string) RunRecord {
	t.Helper()
	record, err := ParseRunRecord(fmt.Appendf(nil, `{"run_id":%q,"work_kind":"ticket",
		"execution_mode":"autonomous","member_id":"alice","device_id":"device","source":"routine",
		"started_at":%q,"work_identity":{"ticket_url":%q}}`, id, started, url))
	if err != nil {
		t.Fatal(err)
	}
	return record
}

// riRecordsOfWork is the admission's read, under the workspace's lock as
// admission holds it.
func riRecordsOfWork(root, member, url string) ([]RunRecord, error) {
	var records []RunRecord
	err := base.NewSharedWrites(root, "").Transaction(func(w *base.Writer) (err error) {
		records, err = OpenRunStore(root).RecordsOf(w, member, WorkIdentity{"ticket_url": url})
		return err
	})
	return records, err
}

// riWholeDay is the window of the UTC day date.
func riWholeDay(t *testing.T, date string) (time.Time, time.Time) {
	t.Helper()
	start, err := time.Parse(time.RFC3339, date+"T00:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	return start, start.Add(24*time.Hour - time.Second)
}

func riRunJournal(root string) string {
	return filepath.Join(root, ".guildbotics/local/cache/task-runs/index.jsonl")
}

func riRunFile(root, id string) string {
	return filepath.Join(root, ".guildbotics/state/task-runs", id, "result.json")
}

// riWriteRunFile writes the record of run id without the store.
func riWriteRunFile(t *testing.T, root, id string, content []byte) {
	t.Helper()
	path := riRunFile(root, id)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
}

func riRunRecordJSON(t *testing.T, record RunRecord) []byte {
	t.Helper()
	data, err := base.EncodeJSON(record)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func riSucceededAt(now string) RunFinish {
	return RunFinish{State: Succeeded, Attributes: map[string]string{}, Now: now}
}

// riRunIDs is the records' run ids, sorted, failing the test on err.
func riRunIDs(t *testing.T, records []RunRecord, err error) []string {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for _, r := range records {
		ids = append(ids, r.RunID)
	}
	slices.Sort(ids)
	return ids
}

func riWantIDs(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, append([]string{}, want...)) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// riBetweenIDs is the ids of the store's runs overlapping the day date.
func riBetweenIDs(t *testing.T, store RunStore, date string) []string {
	t.Helper()
	start, end := riWholeDay(t, date)
	records, err := store.RecordsBetween(start, end)
	return riRunIDs(t, records, err)
}

// riWorkIDs is the ids of the member's runs of url.
func riWorkIDs(t *testing.T, root, member, url string) []string {
	t.Helper()
	records, err := riRecordsOfWork(root, member, url)
	return riRunIDs(t, records, err)
}

func riTransact(t *testing.T, root string, apply func(*base.Writer) error) {
	t.Helper()
	if err := base.NewSharedWrites(root, "").Transaction(apply); err != nil {
		t.Fatal(err)
	}
}

// riIndexedWorkspace is a workspace with an index: `old` ran and ended on 1
// November, `new` started on 10 November and still runs.
func riIndexedWorkspace(t *testing.T) (string, RunStore) {
	t.Helper()
	root := t.TempDir()
	store := OpenRunStore(root)
	// The first read builds the index; the saves after it keep it.
	riWantIDs(t, riWorkIDs(t, root, "alice", "t/1"))
	riTransact(t, root, func(w *base.Writer) error {
		if _, err := store.Start(w, riTaskRun(t, "old", "t/1", "2026-11-01T09:00:00Z"), Redactor{}); err != nil {
			return err
		}
		if _, err := store.Finish(w, "old", riSucceededAt("2026-11-01T10:00:00Z"), Redactor{}); err != nil {
			return err
		}
		_, err := store.Start(w, riTaskRun(t, "new", "t/2", "2026-11-10T09:00:00Z"), Redactor{})
		return err
	})
	if !isFile(riRunJournal(root)) {
		t.Fatal("no index was written")
	}
	return root, store
}

// Reads open only the records the index names for their question: a record
// rewritten without the store is not opened by the reads it was set aside
// from.
func TestReadsOpenOnlyTheRecordsTheIndexNamesForTheirQuestion(t *testing.T) {
	root, store := riIndexedWorkspace(t)
	riWantIDs(t, riBetweenIDs(t, store, "2026-11-10"), "new")
	// Rewritten without the store into a run of the window and of `new`'s
	// work: the reads that the index sets it aside from do not open it.
	moved := riTaskRun(t, "old", "t/2", "2026-11-10T08:00:00Z")
	moved.FinishedAt = nil
	riWriteRunFile(t, root, "old", riRunRecordJSON(t, moved))
	riWantIDs(t, riBetweenIDs(t, store, "2026-11-10"), "new")
	riWantIDs(t, riWorkIDs(t, root, "alice", "t/2"), "new")
	// A broken record outside the window and the work keeps every read
	// working; the reads it answers find it broken as before.
	riWriteRunFile(t, root, "old", []byte("broken"))
	riWantIDs(t, riBetweenIDs(t, store, "2026-11-10"), "new")
	riWantIDs(t, riWorkIDs(t, root, "alice", "t/2"), "new")
	riWantIDs(t, riBetweenIDs(t, store, "2026-11-01"))
	if _, err := riRecordsOfWork(root, "alice", "t/1"); err == nil {
		t.Fatal("a broken record of the work was taken for absent")
	}
	riWantIDs(t, riWorkIDs(t, root, "bob", "t/1"))
}

// Recovery opens only the runs still running.
func TestRecoveryOpensOnlyTheRunsStillRunning(t *testing.T) {
	root, store := riIndexedWorkspace(t)
	riWriteRunFile(t, root, "old", []byte("broken"))
	riTransact(t, root, func(w *base.Writer) error {
		return store.InterruptRunning(w, OpenActivityEvents(root))
	})
	record, err := store.Read("new")
	if err != nil || record == nil || record.Status != Interrupted {
		t.Fatalf("new: %v %v", record, err)
	}
	if data, _ := os.ReadFile(riRunFile(root, "old")); string(data) != "broken" {
		t.Fatalf("old was rewritten: %s", data)
	}
}

// A missing, broken or other-version index is rebuilt from the records, and
// a record that cannot be read when it is built is opened for every
// question.
func TestAMissingBrokenOrOtherVersionIndexIsRebuiltFromTheRecords(t *testing.T) {
	root, store := riIndexedWorkspace(t)
	for _, damage := range []*string{nil, new("garbage\n"), new(`{"version":0}` + "\n"),
		new(`{"version":1}` + "\n" + `{"id":"old","keys":7}` + "\n")} {
		if damage == nil {
			if err := os.Remove(riRunJournal(root)); err != nil {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(riRunJournal(root), []byte(*damage), 0o644); err != nil {
			t.Fatal(err)
		}
		riWantIDs(t, riBetweenIDs(t, store, "2026-11-01"), "old")
		riWantIDs(t, riWorkIDs(t, root, "alice", "t/2"), "new")
	}
	// A record that cannot be read when the index is built is opened for
	// every question: work that may be its own is never taken for absent.
	riWriteRunFile(t, root, "old", []byte("broken"))
	if err := os.Remove(riRunJournal(root)); err != nil {
		t.Fatal(err)
	}
	if _, err := riRecordsOfWork(root, "alice", "t/2"); err == nil {
		t.Fatal("a broken record was set aside")
	}
	riWantIDs(t, riBetweenIDs(t, store, "2026-11-10"), "new")
}

// A save stopped between its record and its index line misses no candidate,
// and the next save starts its lines on a line of their own.
func TestASaveStoppedBetweenItsRecordAndItsIndexLineMissesNoCandidate(t *testing.T) {
	root, store := riIndexedWorkspace(t)
	// The line written before the record, its record, and no line after:
	// the run is opened for every question until it is saved again.
	text, err := os.ReadFile(riRunJournal(root))
	if err != nil {
		t.Fatal(err)
	}
	text = append(text, `{"id":"old","keys":null}`+"\n"...)
	// A line cut short by the stop is left out.
	text = append(text, `{"id":"new","ke`...)
	if err := os.WriteFile(riRunJournal(root), text, 0o644); err != nil {
		t.Fatal(err)
	}
	moved := riTaskRun(t, "old", "t/3", "2026-11-10T08:00:00Z")
	moved.FinishedAt = nil
	riWriteRunFile(t, root, "old", riRunRecordJSON(t, moved))
	riWantIDs(t, riBetweenIDs(t, store, "2026-11-10"), "new", "old")
	riWantIDs(t, riWorkIDs(t, root, "alice", "t/3"), "old")
	// The next save starts its lines on a line of their own.
	riTransact(t, root, func(w *base.Writer) error {
		_, err := store.Finish(w, "old", riSucceededAt("2026-11-10T08:30:00Z"), Redactor{})
		return err
	})
	riWantIDs(t, riBetweenIDs(t, store, "2026-11-11"), "new")
}

// A run written without the store is opened for every question.
func TestARunWrittenWithoutTheStoreIsOpenedForEveryQuestion(t *testing.T) {
	root, store := riIndexedWorkspace(t)
	other := riTaskRun(t, "other", "t/4", "2026-11-10T07:00:00Z")
	other.FinishedAt = new("2026-11-10T07:30:00Z")
	riWriteRunFile(t, root, "other", riRunRecordJSON(t, other))
	riWantIDs(t, riBetweenIDs(t, store, "2026-11-10"), "new", "other")
	riWantIDs(t, riWorkIDs(t, root, "alice", "t/4"), "other")
}

// Saves append to the index only when its keys change, and superseded lines
// are dropped once they outnumber the runs.
func TestSavesAppendToTheIndexAndOnlyWhenItsKeysChange(t *testing.T) {
	root, store := riIndexedWorkspace(t)
	lineCount := func() int {
		data, err := os.ReadFile(riRunJournal(root))
		if err != nil {
			t.Fatal(err)
		}
		return len(lines(string(data)))
	}
	before := lineCount()
	riTransact(t, root, func(w *base.Writer) error {
		seed, err := store.Read("new")
		if err != nil {
			return err
		}
		item := map[string]any{"kind": "evidence", "evidence_type": "reply"}
		if _, err := store.Append(w, *seed, item, "2026-11-10T09:30:00Z", Redactor{}); err != nil {
			return err
		}
		return store.RecordRunner(w, "new", "runner", false)
	})
	if after := lineCount(); after != before {
		t.Fatalf("lines %d, before %d", after, before)
	}
	// Superseded lines are dropped once they outnumber the runs.
	for i := range 600 {
		id := fmt.Sprintf("r%d", i)
		riTransact(t, root, func(w *base.Writer) error {
			r := riTaskRun(t, id, "t/9", "2026-11-12T00:00:00Z")
			r.FinishedAt = nil
			if _, err := store.Start(w, r, Redactor{}); err != nil {
				return err
			}
			_, err := store.Finish(w, id, riSucceededAt("2026-11-12T00:01:00Z"), Redactor{})
			return err
		})
	}
	if n := lineCount(); n <= 2*602+1024 {
		t.Fatalf("lines %d", n)
	}
	// The 600 runs of the day, and `new`, still running since the 10th.
	if n := len(riBetweenIDs(t, store, "2026-11-12")); n != 601 {
		t.Fatalf("runs %d", n)
	}
	if n := lineCount(); n != 603 {
		t.Fatalf("lines %d", n)
	}
}

// An index that can be neither read nor rebuilt leaves every run a
// candidate.
func TestAnIndexThatCannotBeReadOrRebuiltLeavesEveryRunACandidate(t *testing.T) {
	root, store := riIndexedWorkspace(t)
	if err := os.Remove(riRunJournal(root)); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(riRunJournal(root), "blocked"), 0o755); err != nil {
		t.Fatal(err)
	}
	riWantIDs(t, riBetweenIDs(t, store, "2026-11-01"), "old")
	riWantIDs(t, riWorkIDs(t, root, "alice", "t/2"), "new")
}

// A cache that cannot be used leaves the saves and reads working, without a
// lock of its own, and is rebuilt once it can be used again.
func TestACacheThatCannotBeUsedLeavesTheSavesAndReadsWorking(t *testing.T) {
	block := func(root string) string {
		cache := filepath.Join(root, ".guildbotics/local/cache/task-runs")
		if err := os.RemoveAll(cache); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(cache), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cache, []byte("blocked"), 0o644); err != nil {
			t.Fatal(err)
		}
		return cache
	}
	// A workspace whose cache is blocked by a file from the start, and one
	// whose index existed before its cache was blocked.
	fresh := t.TempDir()
	block(fresh)
	blocked, _ := riIndexedWorkspace(t)
	cache := block(blocked)
	// The index keeps no lock of its own whose place could be blocked.
	locked, _ := riIndexedWorkspace(t)
	if err := os.MkdirAll(filepath.Join(locked, ".guildbotics/local/cache/task-runs/index.lock"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{fresh, blocked, locked} {
		store := OpenRunStore(root)
		riTransact(t, root, func(w *base.Writer) error {
			if _, err := store.Start(w, riTaskRun(t, "late", "t/5", "2026-11-10T09:30:00Z"), Redactor{}); err != nil {
				return err
			}
			_, err := store.Finish(w, "late", riSucceededAt("2026-11-10T10:00:00Z"), Redactor{})
			return err
		})
		if !slices.Contains(riBetweenIDs(t, store, "2026-11-10"), "late") {
			t.Fatalf("%s: late is missing", root)
		}
		riWantIDs(t, riWorkIDs(t, root, "alice", "t/5"), "late")
	}
	// Reads do not take the lock the saves wait for, to rebuild into a cache
	// that cannot hold a journal: here they would wait for this transaction.
	started := time.Now()
	riTransact(t, fresh, func(*base.Writer) error {
		riWantIDs(t, riBetweenIDs(t, OpenRunStore(fresh), "2026-11-10"), "late")
		return nil
	})
	if elapsed := time.Since(started); elapsed >= 10*time.Second {
		t.Fatalf("the read waited %v", elapsed)
	}
	// Once the cache can be used again, the index is rebuilt from the records.
	if err := os.Remove(cache); err != nil {
		t.Fatal(err)
	}
	riWantIDs(t, riBetweenIDs(t, OpenRunStore(blocked), "2026-11-11"), "new")
	if !isFile(riRunJournal(blocked)) {
		t.Fatal("the index was not rebuilt")
	}
}

// A save stopped after its first line leaves the run a candidate of every
// question until it is saved again.
func TestASaveStoppedAfterItsFirstLineLeavesTheRunACandidateOfEveryQuestion(t *testing.T) {
	index := openRunIndex(t.TempDir())
	record, err := ParseRunRecord([]byte(`{"run_id":"r","work_kind":"ticket","execution_mode":"autonomous",
		"member_id":"alice","device_id":"d","started_at":"2026-11-01T00:00:00Z","status":"succeeded",
		"finished_at":"2026-11-01T01:00:00Z"}`))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(index.records, "r/result.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, riRunRecordJSON(t, record), 0o644); err != nil {
		t.Fatal(err)
	}
	running := func() []string {
		ids, err := index.candidates(question{kind: runningQuestion}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return append([]string{}, ids...)
	}
	riWantIDs(t, running())
	runningRecord := record
	runningRecord.Status = Running
	if err := index.save("r", keysOf(runningRecord), func() error { return errors.New("stopped") }); err == nil {
		t.Fatal("a stopped save succeeded")
	}
	riWantIDs(t, running(), "r")
	if err := index.save("r", keysOf(record), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	riWantIDs(t, running())
}

// The journal is written as the Rust version writes it (keys in its order,
// an identity's members sorted, none written null) and read back as it is,
// without a rebuild.
func TestTheJournalIsWrittenAndReadAsTheRustVersionWritesIt(t *testing.T) {
	root := t.TempDir()
	store := OpenRunStore(root)
	riWantIDs(t, riBetweenIDs(t, store, "2026-11-01"))
	none := riTaskRun(t, "none", "", "2026-11-01T09:00:00Z")
	none.WorkIdentity = nil
	both := riTaskRun(t, "both", "", "2026-11-01T09:00:00Z")
	both.WorkIdentity = WorkIdentity{"z": "1", "a": "2", "m": "3"}
	riTransact(t, root, func(w *base.Writer) error {
		for _, r := range []RunRecord{none, both} {
			if _, err := store.Start(w, r, Redactor{}); err != nil {
				return err
			}
		}
		return nil
	})
	keys := func(identity string) string {
		return `{"member":"alice","identity":` + identity +
			`,"started":"2026-11-01T09:00:00Z","finished":null,"running":true}`
	}
	want := strings.Join([]string{`{"version":1}`,
		`{"id":"none","keys":null}`, `{"id":"none","keys":` + keys("null") + `}`,
		`{"id":"both","keys":null}`, `{"id":"both","keys":` + keys(`{"a":"2","m":"3","z":"1"}`) + `}`,
		""}, "\n")
	journal := func() string {
		data, err := os.ReadFile(riRunJournal(root))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	if got := journal(); got != want {
		t.Fatalf("journal:\n%s\nwant:\n%s", got, want)
	}
	// A record changed without the store: a read that trusts the journal
	// still finds the run running, and leaves the journal as it was.
	ended := none
	ended.Status, ended.FinishedAt = Succeeded, new("2026-11-01T10:00:00Z")
	riWriteRunFile(t, root, "none", riRunRecordJSON(t, ended))
	ids, err := store.index.candidates(question{kind: runningQuestion}, nil)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(ids)
	riWantIDs(t, ids, "both", "none")
	if got := journal(); got != want {
		t.Fatalf("the journal was rebuilt:\n%s", got)
	}
}
