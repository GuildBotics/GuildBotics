package commands

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"guildbotics/go/internal/environment"
)

func receiptAt(issued uint64) string { return fmt.Sprintf("server.%d.%s", issued, uuid.NewString()) }

// A receipt's ID is accepted for a day from when it was issued, by the
// server process that issued it only; a kept run's result goes with its ID,
// a run under way stays.
func TestReceiptIDsExpireAndBelongToOneServerProcess(t *testing.T) {
	t.Parallel()
	id := receiptAt(100000)
	ttl := uint64(ReceiptTTL)
	for _, c := range []struct {
		instance string
		now      uint64
		ok       bool
	}{{"server", 100000, true}, {"server", 99999, false}, {"server", 100000 + ttl, false}, {"restarted", 100000, false}} {
		if issued, ok := issuedAt(id, c.instance, c.now); ok != c.ok || ok && issued != 100000 {
			t.Errorf("%+v: %d %t", c, issued, ok)
		}
	}
	for _, invalid := range []string{"server.100000.invalid", "server.100000." + uuid.NewString() + strings.Repeat("x", 100)} {
		if _, ok := issuedAt(invalid, "server", 100000); ok {
			t.Errorf("%s accepted", invalid)
		}
	}
	r := Receipts{entries: map[string]*receipt{"running": {issued: 0}, "finished": {issued: 0, result: &Answer{Status: 200}}}}
	r.prune(ttl)
	if _, ok := r.entries["running"]; !ok {
		t.Error("a run under way was dropped")
	}
	if _, ok := r.entries["finished"]; ok {
		t.Error("an expired result was kept")
	}
}

// A full store makes room by evicting its oldest ended run, never one under
// way, and an evicted ID, or one older than any evicted, never starts work
// again.
func TestCompletedReceiptsMakeRoomWithoutReplayingRetiredIDs(t *testing.T) {
	t.Parallel()
	r := Receipts{Now: time.Now}
	first := r.Time()
	running := receiptAt(first)
	if refusal := r.admit(running, "server", r.Time()); refusal != nil {
		t.Fatal(refusal)
	}
	type retired struct {
		id     string
		issued uint64
	}
	var ended []retired
	for range ReceiptCapacity * 2 {
		issued := r.Time()
		next := receiptAt(issued)
		if refusal := r.admit(next, "server", r.Time()); refusal != nil {
			t.Fatal(refusal)
		}
		r.entries[next].result = &Answer{Status: 200}
		ended = append(ended, retired{next, issued})
		if _, ok := r.entries[running]; !ok || len(r.entries) > ReceiptCapacity {
			t.Fatalf("%d entries, running kept %t", len(r.entries), ok)
		}
	}
	old := ended[0]
	if _, ok := r.entries[old.id]; ok {
		t.Fatal("the oldest ended run was kept")
	}
	for _, id := range []string{old.id, receiptAt(old.issued), receiptAt(first)} {
		if refusal := r.admit(id, "server", r.Time()); refusal == nil || refusal.Code != "command_result_missing" {
			t.Errorf("%s: %+v", id, refusal)
		}
	}
	if r.Time() <= r.retired {
		t.Error("the floor is ahead of the clock")
	}
	// A delayed ID newer than the floor but older than the next eviction
	// is refused without losing another kept result.
	floor, next := r.retired, uint64(0)
	for _, entry := range r.entries {
		if entry.result != nil && (next == 0 || entry.issued < next) {
			next = entry.issued
		}
	}
	if refusal := r.admit(receiptAt(next), "server", r.Time()); refusal == nil || refusal.Code != "command_result_missing" ||
		r.retired != floor || len(r.entries) != ReceiptCapacity {
		t.Errorf("%+v, floor %d, %d entries", refusal, r.retired, len(r.entries))
	}
	delete(r.entries, ended[len(ended)-1].id)
	if refusal := r.admit(old.id, "server", r.Time()); refusal == nil || refusal.Code != "command_result_missing" {
		t.Errorf("with room: %+v", refusal)
	}
}

// Evicting a run issued before the floor leaves the floor where it was.
func TestTheEvictionFloorNeverMovesBackwards(t *testing.T) {
	t.Parallel()
	r := Receipts{retired: 20, entries: map[string]*receipt{}}
	for n := range ReceiptCapacity {
		r.entries[fmt.Sprint(n)] = &receipt{issued: uint64(n) + 1, result: &Answer{Status: 200}}
	}
	if refusal := r.admit(receiptAt(1000), "server", 1000); refusal != nil {
		t.Fatal(refusal)
	}
	if _, ok := r.entries["1"]; r.retired != 20 || !ok {
		t.Errorf("floor %d, second kept %t", r.retired, ok)
	}
}

// No two callers are given the same time, and each caller's times rise.
func TestReceiptTimesStayUniqueAcrossConcurrentCallers(t *testing.T) {
	t.Parallel()
	r := Receipts{Now: time.Now}
	var wg sync.WaitGroup
	times := make([][]uint64, 4)
	for i := range times {
		wg.Go(func() {
			for range 256 {
				times[i] = append(times[i], r.Time())
			}
		})
	}
	wg.Wait()
	var all []uint64
	for _, worker := range times {
		if !slices.IsSorted(worker) {
			t.Error("a caller's times fell")
		}
		all = append(all, worker...)
	}
	slices.Sort(all)
	if len(slices.Compact(all)) != 4*256 {
		t.Error("two callers were given one time")
	}
}

// Uploads are kept apart, each under its own ID, through a restart; a run
// mounts only what it selects, read-only.
func TestUploadsAreIndependentPersistentAndExplicitlySelected(t *testing.T) {
	t.Parallel()
	store := Inputs{Root: filepath.Join(t.TempDir(), "inputs")}
	first, a, err := store.Upload("../../a.txt", strings.NewReader("a"))
	if err != nil {
		t.Fatal(err)
	}
	second, b, err := store.Upload("b.txt", strings.NewReader("b"))
	if err != nil {
		t.Fatal(err)
	}
	if first == second || filepath.Dir(a) == filepath.Dir(b) || filepath.Base(a) != "a.txt" {
		t.Fatalf("%s %s", a, b)
	}
	if mounts, err := store.Mounts(nil); err != nil || len(mounts) != 0 {
		t.Errorf("none selected: %v %v", mounts, err)
	}
	reopened := Inputs{Root: store.Root}
	mounts, err := reopened.Mounts([]string{first})
	if err != nil || len(mounts) != 1 || !mounts[0].Readonly || mounts[0].Host != filepath.Dir(a) {
		t.Fatalf("%+v %v", mounts, err)
	}
	if guest, err := environment.GuestPath(mounts[0].Host); err != nil || mounts[0].Guest != guest {
		t.Errorf("guest %s %v", mounts[0].Guest, err)
	}
	if _, err := reopened.Mounts([]string{"../outside"}); err == nil {
		t.Error("an ID that is no upload's was mounted")
	}
	many := make([]string, maxInputFiles+1)
	for i := range many {
		many[i] = first
	}
	if _, err := reopened.Mounts(many); err == nil {
		t.Error("more uploads than a run takes were mounted")
	}
	if _, _, err := store.Upload("empty", strings.NewReader("")); err != ErrInputEmpty {
		t.Errorf("empty: %v", err)
	}
	if _, _, err := store.Upload("big", strings.NewReader(strings.Repeat("x", MaxInputFile+1))); err != ErrInputTooLarge {
		t.Errorf("too large: %v", err)
	}
	entries, err := os.ReadDir(store.Root)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if names, _ := os.ReadDir(filepath.Join(store.Root, entry.Name())); slices.ContainsFunc(names, func(e os.DirEntry) bool { return e.Name() == pendingInput }) {
			t.Errorf("%s kept a partial upload", entry.Name())
		}
	}
}

// What a client names its upload is kept as the last part of its path,
// trimmed, without control characters and at most 60 characters long; a
// name that is nothing or a dot is "file".
func TestAnUploadKeepsTheLastPartOfItsName(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("あ", 70)
	for sent, want := range map[string]string{
		"../../a.txt": "a.txt", `C:\Users\someone\b.png`: "b.png", "  c.txt  ": "c.txt", "d\x00\x1fe.txt": "de.txt",
		long: strings.Repeat("あ", 60), "": "file", ".": "file", "..": "file", "dir/": "file",
	} {
		if got := inputName(sent); got != want {
			t.Errorf("%q: %q", sent, got)
		}
	}
}
