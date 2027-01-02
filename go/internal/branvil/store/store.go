// Package store is Branvil's database: one bbolt file whose buckets, keys and
// values are those of the Rust build's redb tables, the record encoding, and
// the bounded paths its reads and writes take.
package store

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"math/bits"
	"sync/atomic"
	"time"

	"go.etcd.io/bbolt"
	bolterrors "go.etcd.io/bbolt/errors"

	"guildbotics/go/internal/base"
)

// NoLimit reads a whole range.
const NoLimit = math.MaxInt

// openTimeout is how long Open waits for another process's lock on the file.
const openTimeout = 100 * time.Millisecond

// Raw is a key and its value.
type Raw struct {
	Key, Value []byte
}

// Bound is one end of a range: nil Key is no bound.
type Bound struct {
	Key      []byte
	Excluded bool
}

// Included is a bound that includes key.
func Included(key []byte) Bound { return Bound{Key: key} }

// Excluded is a bound that excludes key.
func Excluded(key []byte) Bound { return Bound{Key: key, Excluded: true} }

// Reader reads one transaction's snapshot; a Writer is one.
type Reader struct {
	tx *bbolt.Tx
}

func (r *Reader) bucket(table Table) (*bbolt.Bucket, error) {
	b := r.tx.Bucket([]byte(table))
	if b == nil {
		return nil, fmt.Errorf("storage: no table %s", table)
	}
	return b, nil
}

// CheckRows visits the key and value of every row, retaining neither.
func (r *Reader) CheckRows(table Table, check func(key, value []byte) error) error {
	b, err := r.bucket(table)
	if err != nil {
		return err
	}
	return b.ForEach(func(key, value []byte) error {
		if value == nil {
			return fmt.Errorf("%s key %x: unexpected nested bucket", table, key)
		}
		if err := check(key, value); err != nil {
			return fmt.Errorf("%s key %x: %s", table, key, base.DecodeReason("", err))
		}
		return nil
	})
}

// CheckMetadata reads the two metadata records with their respective types.
func (r *Reader) CheckMetadata() error {
	return r.CheckRows(Meta, func(key, value []byte) error {
		switch {
		case bytes.Equal(key, versionKey()):
			var version uint64
			return Decode(value, &version)
		case bytes.Equal(key, uncheckedKey()):
			var unchecked bool
			return Decode(value, &unchecked)
		default:
			return errors.New("unknown metadata record")
		}
	})
}

// GetRaw is the value under key, or nil when there is none.
func (r *Reader) GetRaw(table Table, key []byte) ([]byte, error) {
	b, err := r.bucket(table)
	if err != nil {
		return nil, err
	}
	k, v := b.Cursor().Seek(key)
	if k == nil || !bytes.Equal(k, key) {
		return nil, nil
	}
	return append([]byte{}, v...), nil
}

// Get decodes the record under key into v and reports whether there is one.
func (r *Reader) Get(table Table, key []byte, v any) (bool, error) {
	raw, err := r.GetRaw(table, key)
	if err != nil || raw == nil {
		return false, err
	}
	return true, Decode(raw, v)
}

// Exists is whether there is a value under key.
func (r *Reader) Exists(table Table, key []byte) (bool, error) {
	raw, err := r.GetRaw(table, key)
	return raw != nil, err
}

// Range reads up to limit entries between start and end, from the end
// backwards when reverse.
func (r *Reader) Range(table Table, start, end Bound, limit int, reverse bool) ([]Raw, error) {
	b, err := r.bucket(table)
	if err != nil {
		return nil, err
	}
	afterStart := func(k []byte) bool {
		c := bytes.Compare(k, start.Key)
		return start.Key == nil || c > 0 || c == 0 && !start.Excluded
	}
	beforeEnd := func(k []byte) bool {
		c := bytes.Compare(k, end.Key)
		return end.Key == nil || c < 0 || c == 0 && !end.Excluded
	}
	c := b.Cursor()
	var k, v []byte
	step := c.Next
	if reverse {
		step = c.Prev
		if end.Key == nil {
			k, v = c.Last()
		} else if k, v = c.Seek(end.Key); k == nil {
			k, v = c.Last()
		} else if !beforeEnd(k) {
			k, v = c.Prev()
		}
	} else if start.Key == nil {
		k, v = c.First()
	} else if k, v = c.Seek(start.Key); k != nil && !afterStart(k) {
		k, v = c.Next()
	}
	var out []Raw
	for ; k != nil && afterStart(k) && beforeEnd(k) && len(out) < limit; k, v = step() {
		out = append(out, Raw{append([]byte{}, k...), append([]byte{}, v...)})
	}
	return out, nil
}

// PrefixRaw reads up to limit entries whose key starts with prefix, strictly
// after after when it is given.
func (r *Reader) PrefixRaw(table Table, prefix, after []byte, limit int) ([]Raw, error) {
	start := Included(prefix)
	if after != nil {
		start = Excluded(after)
	}
	return r.Range(table, start, Excluded(PrefixEnd(prefix)), limit, false)
}

// PrefixKeys are the keys that start with prefix.
func (r *Reader) PrefixKeys(table Table, prefix []byte) ([][]byte, error) {
	raws, err := r.PrefixRaw(table, prefix, nil, NoLimit)
	keys := make([][]byte, len(raws))
	for i, raw := range raws {
		keys[i] = raw.Key
	}
	return keys, err
}

// PrefixAll decodes every record whose key starts with prefix.
func PrefixAll[T any](r *Reader, table Table, prefix []byte) ([]T, error) {
	raws, err := r.PrefixRaw(table, prefix, nil, NoLimit)
	if err != nil {
		return nil, err
	}
	out := make([]T, len(raws))
	for i, raw := range raws {
		if err := Decode(raw.Value, &out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Writer is a write transaction.
type Writer struct {
	Reader
}

// Put stores v's encoding under key.
func (w *Writer) Put(table Table, key []byte, v any) error {
	raw, err := Encode(v)
	if err != nil {
		return err
	}
	return w.PutRaw(table, key, raw)
}

// PutRaw stores value under key.
func (w *Writer) PutRaw(table Table, key, value []byte) error {
	b, err := w.bucket(table)
	if err != nil {
		return err
	}
	return b.Put(key, value)
}

// Del removes key and reports whether it was there.
func (w *Writer) Del(table Table, key []byte) (bool, error) {
	there, err := w.Exists(table, key)
	if err != nil || !there {
		return false, err
	}
	b, err := w.bucket(table)
	if err != nil {
		return false, err
	}
	return true, b.Delete(key)
}

// Clear removes every entry of table (the index rebuild).
func (w *Writer) Clear(table Table) error {
	if err := w.tx.DeleteBucket([]byte(table)); err != nil {
		return err
	}
	_, err := w.tx.CreateBucket([]byte(table))
	return err
}

// Drop removes a table that this schema version no longer has.
func (w *Writer) Drop(name string) error {
	if err := w.tx.DeleteBucket([]byte(name)); !errors.Is(err, bolterrors.ErrBucketNotFound) {
		return err
	}
	return nil
}

// Next is the next value of a named counter, starting at 1.
func (w *Writer) Next(counter string) (uint64, error) {
	key := Key{}.S(counter)
	var current uint64
	if _, err := w.Get(Counters, key, &current); err != nil {
		return 0, err
	}
	return current + 1, w.Put(Counters, key, current+1)
}

// Encode is a record's JSON, as serde_json writes it.
func Encode(v any) ([]byte, error) {
	raw, err := base.EncodeJSON(v)
	if err != nil {
		return nil, fmt.Errorf("encode: %w", err)
	}
	return raw, nil
}

// Decode reads a record's JSON as serde reads it.
func Decode(raw []byte, v any) error {
	if err := base.DecodeJSON(raw, v); err != nil {
		return fmt.Errorf("decode: %w", err)
	}
	return nil
}

// Store is the database and the bounded paths its work takes: one writer at
// a time, and up to the configured number of readers.
type Store struct {
	db     *bbolt.DB
	reads  chan struct{}
	writes chan struct{}
	stats  Stats
}

// Open opens (or creates) the database at path, creates the missing tables,
// and checks the schema version.
func Open(path string, readConcurrency int) (*Store, error) {
	return open(path, readConcurrency, true, SchemaVersion)
}

// OpenExisting opens a store for offline validation without repairing its
// metadata or creating any missing tables before the checks can see them.
func OpenExisting(path string, readConcurrency int) (*Store, error) {
	return open(path, readConcurrency, false, SchemaVersion)
}

// Open59 opens only a schema 59 database for offline bundle restoration.
func Open59(path string) (*Store, error) { return open(path, 1, false, 59) }

func open(path string, readConcurrency int, create bool, expected uint64) (*Store, error) {
	db, err := bbolt.Open(path, 0o600, &bbolt.Options{Timeout: openTimeout})
	if errors.Is(err, bolterrors.ErrTimeout) {
		return nil, fmt.Errorf("%s is already open by another GuildBotics process (stop the server first)", path)
	}
	if err != nil {
		return nil, fmt.Errorf("cannot open %s: %w", path, err)
	}
	verify := func(tx *bbolt.Tx) error {
		if create {
			if err := createTables(tx); err != nil {
				return err
			}
		}
		w := &Writer{Reader{tx}}
		var version uint64
		found, err := w.Get(Meta, versionKey(), &version)
		switch {
		case err != nil:
			return fmt.Errorf("%s key %x: %s", Meta, versionKey(), base.DecodeReason("", err))
		case !found && create:
			return w.Put(Meta, versionKey(), uint64(SchemaVersion))
		case !found:
			return fmt.Errorf("%s key %x: schema version is missing", Meta, versionKey())
		case version != expected:
			return fmt.Errorf("%s has schema version %d; this build reads only version %d (start from a new data directory)",
				path, version, expected)
		}
		return nil
	}
	if create {
		err = db.Update(verify)
	} else {
		err = db.View(verify)
	}
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	return &Store{
		db:     db,
		reads:  make(chan struct{}, max(readConcurrency, 1)),
		writes: make(chan struct{}, 1),
	}, nil
}

func versionKey() []byte { return Key{}.S("schema_version") }

// uncheckedKey is set by an upgrade, in the transaction that finishes it,
// and removed by a passing `server hub-data check`; the server refuses the
// database meanwhile.
func uncheckedKey() []byte { return Key{}.S("unchecked") }

// Unchecked is whether an upgrade changed the database and no check has
// passed since.
func (r *Reader) Unchecked() (bool, error) {
	var unchecked bool
	_, err := r.Get(Meta, uncheckedKey(), &unchecked)
	return unchecked, err
}

// Checked records that the database has passed `server hub-data check`.
func (w *Writer) Checked() error {
	_, err := w.Del(Meta, uncheckedKey())
	return err
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// Stats is how the store's work queued.
func (s *Store) Stats() *Stats { return &s.stats }

// Read runs f in a read transaction, once a reader slot is free.
func (s *Store) Read(f func(r *Reader) error) error {
	s.stats.readQueue.Add(1)
	defer s.stats.readQueue.Add(^uint64(0))
	asked := time.Now()
	s.reads <- struct{}{}
	defer func() { <-s.reads }()
	s.stats.readWait.Record(micros(asked))
	started := time.Now()
	defer func() { s.stats.readHold.Record(micros(started)) }()
	return s.db.View(func(tx *bbolt.Tx) error { return f(&Reader{tx}) })
}

// Write runs f in one write transaction, once the writer slot is free, and
// commits it, durably, when f succeeds.
func (s *Store) Write(f func(w *Writer) error) error {
	ahead := s.stats.writeQueue.Add(1) - 1
	defer s.stats.writeQueue.Add(^uint64(0))
	s.stats.writeQueueOnArrival.Record(ahead)
	asked := time.Now()
	s.writes <- struct{}{}
	defer func() { <-s.writes }()
	s.stats.writeWait.Record(micros(asked))
	started := time.Now()
	defer func() { s.stats.writeHold.Record(micros(started)) }()
	tx, err := s.db.Begin(true)
	if err != nil {
		return err
	}
	if err := f(&Writer{Reader{tx}}); err != nil {
		_ = tx.Rollback()
		return err
	}
	committing := time.Now()
	if err := tx.Commit(); err != nil {
		return err
	}
	s.stats.commit.Record(micros(committing))
	return nil
}

func micros(since time.Time) uint64 {
	return uint64(max(time.Since(since).Microseconds(), 0))
}

// Stats is how storage work queues behind the single writer and the bounded
// readers (`GET /api/v1/admin/diagnostics`).
type Stats struct {
	// writeQueue counts the write transactions waiting or running.
	writeQueue atomic.Uint64
	// writeQueueOnArrival is how many were already queued when a writer came.
	writeQueueOnArrival Histogram
	// writeWait is the microseconds from asking to write to the writer slot.
	writeWait Histogram
	// writeHold is the microseconds the writer slot was held.
	writeHold Histogram
	// commit is the microseconds of the durable commit alone.
	commit    Histogram
	readQueue atomic.Uint64
	readWait  Histogram
	readHold  Histogram
}

// StatsSnapshot is Stats as the diagnostics show it.
type StatsSnapshot struct {
	Writes struct {
		Queued         uint64            `json:"queued"`
		QueueOnArrival HistogramSnapshot `json:"queue_on_arrival"`
		WaitUs         HistogramSnapshot `json:"wait_us"`
		HoldUs         HistogramSnapshot `json:"hold_us"`
		CommitUs       HistogramSnapshot `json:"commit_us"`
	} `json:"writes"`
	Reads struct {
		Queued uint64            `json:"queued"`
		WaitUs HistogramSnapshot `json:"wait_us"`
		HoldUs HistogramSnapshot `json:"hold_us"`
	} `json:"reads"`
}

// Snapshot reads the counts now.
func (s *Stats) Snapshot() StatsSnapshot {
	var out StatsSnapshot
	out.Writes.Queued = s.writeQueue.Load()
	out.Writes.QueueOnArrival = s.writeQueueOnArrival.Snapshot()
	out.Writes.WaitUs = s.writeWait.Snapshot()
	out.Writes.HoldUs = s.writeHold.Snapshot()
	out.Writes.CommitUs = s.commit.Snapshot()
	out.Reads.Queued = s.readQueue.Load()
	out.Reads.WaitUs = s.readWait.Snapshot()
	out.Reads.HoldUs = s.readHold.Snapshot()
	return out
}

// histogramBuckets reach 2^41 (microseconds: 25 days); larger values share
// the last bucket.
const histogramBuckets = 4 + 4*39

// Histogram counts values in buckets about 19% wide: values below 4 have a
// bucket each, and every power-of-two range above is split into four.
type Histogram struct {
	buckets  [histogramBuckets]atomic.Uint64
	sum, top atomic.Uint64
}

func bucketOf(value uint64) int {
	if value < 4 {
		return int(value)
	}
	exp := 63 - bits.LeadingZeros64(value)
	sub := int(value>>(exp-2)) & 3
	return min(4+(exp-2)*4+sub, histogramBuckets-1)
}

// upperOf is the largest value of a bucket.
func upperOf(bucket int) uint64 {
	if bucket < 4 {
		return uint64(bucket)
	}
	exp := (bucket-4)/4 + 2
	sub := uint64((bucket - 4) % 4)
	return (5+sub)<<(exp-2) - 1
}

// Record counts one value.
func (h *Histogram) Record(value uint64) {
	h.buckets[bucketOf(value)].Add(1)
	h.sum.Add(value)
	for {
		top := h.top.Load()
		if value <= top || h.top.CompareAndSwap(top, value) {
			return
		}
	}
}

// HistogramSnapshot is a histogram's counts, with the non-empty buckets as
// [largest value of the bucket, count].
type HistogramSnapshot struct {
	Count   uint64      `json:"count"`
	Sum     uint64      `json:"sum"`
	Max     uint64      `json:"max"`
	Buckets [][2]uint64 `json:"buckets"`
}

// Snapshot reads the counts now.
func (h *Histogram) Snapshot() HistogramSnapshot {
	out := HistogramSnapshot{Sum: h.sum.Load(), Max: h.top.Load(), Buckets: [][2]uint64{}}
	for i := range h.buckets {
		if n := h.buckets[i].Load(); n > 0 {
			out.Buckets = append(out.Buckets, [2]uint64{upperOf(i), n})
			out.Count += n
		}
	}
	return out
}

// CheckStructure checks the database's pages and free list.
func (s *Store) CheckStructure() error {
	return s.db.View(func(tx *bbolt.Tx) error {
		var problems []error
		for err := range tx.Check() {
			problems = append(problems, err)
		}
		return errors.Join(problems...)
	})
}

// Export writes a consistent copy of the database and reports the number
// of records in each table of that copy.
func (s *Store) Export(path string) (counts map[string]uint64, err error) {
	err = s.Read(func(r *Reader) error {
		if counts, err = r.Counts(); err != nil {
			return err
		}
		return r.tx.CopyFile(path, 0o600)
	})
	return counts, err
}

// Counts are the number of records in each table.
func (r *Reader) Counts() (map[string]uint64, error) {
	counts := map[string]uint64{}
	err := r.tx.ForEach(func(name []byte, b *bbolt.Bucket) error {
		counts[string(name)] = uint64(b.Stats().KeyN)
		return nil
	})
	return counts, err
}

// Version is the schema version of the database at path, read without
// changing the file.
func Version(path string) (version uint64, err error) {
	db, err := bbolt.Open(path, 0600, &bbolt.Options{Timeout: openTimeout, ReadOnly: true})
	if err != nil {
		return 0, err
	}
	defer db.Close()
	err = db.View(func(tx *bbolt.Tx) error {
		_, err := (&Reader{tx}).Get(Meta, versionKey(), &version)
		return err
	})
	return version, err
}

func createTables(tx *bbolt.Tx) error {
	for _, table := range append(PrimaryTables[:len(PrimaryTables):len(PrimaryTables)], IndexTables...) {
		if _, err := tx.CreateBucketIfNotExists([]byte(table)); err != nil {
			return err
		}
	}
	return nil
}

// Upgrade converts a store of version from, which gets the tables that
// version did not have, and commits the conversion and
// the marker of version to together. One already of version to is left alone.
func Upgrade(path string, from, to uint64, convert func(*Writer) error) (bool, error) {
	db, err := bbolt.Open(path, 0600, &bbolt.Options{Timeout: openTimeout})
	if err != nil {
		return false, err
	}
	defer db.Close()
	changed := false
	err = db.Update(func(tx *bbolt.Tx) error {
		w := &Writer{Reader{tx}}
		var version uint64
		if _, err := w.Get(Meta, versionKey(), &version); err != nil {
			return err
		}
		if version == to {
			return nil
		}
		if version != from {
			return fmt.Errorf("cannot upgrade schema version %d", version)
		}
		if err := createTables(tx); err != nil {
			return err
		}
		if err := convert(w); err != nil {
			return err
		}
		if err := w.Put(Meta, uncheckedKey(), true); err != nil {
			return err
		}
		changed = true
		return w.Put(Meta, versionKey(), to)
	})
	return changed, err
}
