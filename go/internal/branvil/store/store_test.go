package store

import (
	"bytes"
	"math"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func TestKeysOrderElementWise(t *testing.T) {
	t.Parallel()
	a, ab, a10 := Key{}.S("a").U(2), Key{}.S("ab").U(1), Key{}.S("a").U(10)
	if bytes.Compare(a, ab) >= 0 {
		t.Error("a shorter string sorts first whatever follows")
	}
	if bytes.Compare(a, a10) >= 0 {
		t.Error("integers sort numerically")
	}
	if bytes.Equal(Key{}.S("a").S("b\x00c"), Key{}.S("a\x00b").S("c")) {
		t.Error(`"a" + "b\0c" collides with "a\0b" + "c"`)
	}
	parts, ok := DecodeKey(Key{}.S("x\x00y").U(7), "su")
	if want := []KeyPart{{Str: "x\x00y", String: true}, {Num: 7}}; !ok || !reflect.DeepEqual(parts, want) {
		t.Errorf("decoded %v, %v", parts, ok)
	}
}

func TestPrefixEndCoversEveryExtension(t *testing.T) {
	t.Parallel()
	end := PrefixEnd(Key{}.S("t"))
	if bytes.Compare(Key{}.S("t").U(math.MaxUint64), end) >= 0 {
		t.Error("an extension sorts after the end")
	}
	if bytes.Compare(Key{}.S("u"), end) < 0 {
		t.Error("the next prefix sorts before the end")
	}
	if PrefixEnd([]byte{0xff, 0xff}) != nil {
		t.Error("all 0xff has an end")
	}
}

func TestHistogramBucketsCoverEveryValueOnce(t *testing.T) {
	t.Parallel()
	values := []uint64{math.MaxUint64 / 2, math.MaxUint64}
	for v := range uint64(5000) {
		values = append(values, v)
	}
	for _, v := range values {
		if b := bucketOf(v); b < histogramBuckets-1 && (v > upperOf(b) || b > 0 && v <= upperOf(b-1)) {
			t.Errorf("%d is not in its bucket %d", v, b)
		}
	}
	if upperOf(7) != 7 || upperOf(8) != 9 || upperOf(11) != 15 {
		t.Errorf("uppers %d %d %d", upperOf(7), upperOf(8), upperOf(11))
	}
	var h Histogram
	for _, v := range []uint64{0, 1, 1, 9, 1000} {
		h.Record(v)
	}
	want := HistogramSnapshot{Count: 5, Sum: 1011, Max: 1000, Buckets: [][2]uint64{{0, 1}, {1, 2}, {9, 1}, {1023, 1}}}
	if got := h.Snapshot(); !reflect.DeepEqual(got, want) {
		t.Errorf("snapshot %+v", got)
	}
}

func TestWritesAndReadsAreCounted(t *testing.T) {
	t.Parallel()
	s, err := Open(filepath.Join(t.TempDir(), "b.db"), 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	var wg sync.WaitGroup
	for i := range uint64(8) {
		wg.Go(func() {
			if err := s.Write(func(w *Writer) error { return w.Put(Members, Key{}.U(i), i) }); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	var three uint64
	if err := s.Read(func(r *Reader) error { _, err := r.Get(Members, Key{}.U(3), &three); return err }); err != nil || three != 3 {
		t.Fatalf("read %d: %v", three, err)
	}
	got := s.Stats().Snapshot()
	w := got.Writes
	if w.Queued != 0 || w.WaitUs.Count != 8 || w.HoldUs.Count != 8 || w.CommitUs.Count != 8 || w.QueueOnArrival.Count != 8 {
		t.Errorf("writes %+v", w)
	}
	if got.Reads.WaitUs.Count != 1 || got.Reads.Queued != 0 {
		t.Errorf("reads %+v", got.Reads)
	}
}

// Only this build's version opens, and a second opener is refused at once.
func TestOnlyTheCurrentVersionOpensAndOnlyOnce(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "branvil.db")
	s, err := Open(path, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path, 1); err == nil || !strings.Contains(err.Error(), "already open by another GuildBotics process (stop the server first)") {
		t.Errorf("second open: %v", err)
	}
	if err := s.Write(func(w *Writer) error { return w.Put(Meta, versionKey(), uint64(SchemaVersion+1)) }); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	if _, err := Open(path, 1); err == nil || !strings.Contains(err.Error(), "schema version 60") {
		t.Errorf("a newer version opened: %v", err)
	}
}
