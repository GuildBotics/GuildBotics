package branvil

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"

	"guildbotics/go/internal/branvil/store"
)

// Offline maintenance of the data directory: the server must be stopped,
// since the database refuses a second opener.

// recordCheck reads a primary table and optionally derives its indexes.
type recordCheck func(*store.Reader, store.Table, *[]ixEntry) error

type primaryRecord struct {
	check   recordCheck
	indexed bool
}

var primaryRecords = map[store.Table]primaryRecord{
	store.Meta:     {check: func(r *store.Reader, _ store.Table, _ *[]ixEntry) error { return r.CheckMetadata() }},
	store.Counters: plainRecord[uint64](),
	store.Members:  plainRecord[Member](),
	store.Avatars: {check: func(r *store.Reader, _ store.Table, _ *[]ixEntry) error {
		return r.CheckRows(store.Avatars, func(_ []byte, value []byte) error {
			if imageType(value) == "" {
				return errors.New("unreadable picture")
			}
			return nil
		})
	}},
	store.Tokens:      indexRecord(func(_ []byte, x *Token) []ixEntry { return tokenIndex(x) }),
	store.Repos:       indexRecord(func(_ []byte, x *Repo) []ixEntry { return repoIndex(x) }),
	store.Workspaces:  indexRecord(func(_ []byte, x *Workspace) []ixEntry { return workspaceIndex(x) }),
	store.Tickets:     indexRecord(func(_ []byte, x *Ticket) []ixEntry { return ticketIndex(x) }),
	store.TicketMoves: plainRecord[ItemID](),
	store.Comments:    indexRecord(func(k []byte, x *Comment) []ixEntry { return commentIndex(x, k) }),
	store.Attachments: plainRecord[Attachment](),
	store.Landing:     plainRecord[landingRecord](),
	store.Pulls:       indexRecord(func(_ []byte, x *Pull) []ixEntry { return pullIndex(x) }),
	store.Reviews: indexRecord(func(k []byte, x *Review) []ixEntry {
		return entryIndex(x.ID, "review", pullOwner(k, "suu"), k)
	}),
	store.Threads: plainRecord[Thread](),
	store.Inline: indexRecord(func(k []byte, x *InlineComment) []ixEntry {
		return entryIndex(x.ID, "inline", pullOwner(k, "suuu"), k)
	}),
	store.Refs:    plainRecord[string](),
	store.Journal: plainRecord[journalEntry](),
	store.Idempotency: indexRecord(func(k []byte, x *IdempotencyRecord) []ixEntry {
		parts, ok := store.DecodeKey(k, "ss")
		if !ok {
			return nil
		}
		return idempotencyIndex(parts[0].Str, parts[1].Str, x)
	}),
	store.RepairPending:   plainRecord[repairPending](),
	store.CINarrowings:    indexRecord(func(_ []byte, x *narrowing) []ixEntry { return narrowingIndex(x) }),
	store.CIVerifications: plainRecord[verification](),
	store.CIReleases:      plainRecord[releaseState](),
	store.CIReleasePoints: plainRecord[[]releaseNote](),
	store.CIRuns:          indexRecord(func(_ []byte, x *Run) []ixEntry { return runIndex(x) }),
	store.CIAttempts:      indexRecord(func(_ []byte, x *Attempt) []ixEntry { return attemptIndex(x) }),
	store.CITestFailures:  plainRecord[[]TestFailure](),
	store.Registered:      plainRecord[registeredRecord](),
	store.Notices:         indexRecord(func(_ []byte, x *notice) []ixEntry { return noticeIndex(x) }),
}

func pullOwner(key []byte, kinds string) string {
	parts, ok := store.DecodeKey(key, kinds)
	if !ok {
		return ""
	}
	return fmt.Sprintf("pull:%s:%d", parts[0].Str, parts[1].Num)
}

func plainRecord[T any]() primaryRecord {
	return primaryRecord{check: decodeRows[T](nil)}
}

func indexRecord[T any](index func([]byte, *T) []ixEntry) primaryRecord {
	return primaryRecord{check: decodeRows(index), indexed: true}
}

func decodeRows[T any](index func([]byte, *T) []ixEntry) recordCheck {
	return func(r *store.Reader, table store.Table, out *[]ixEntry) error {
		return r.CheckRows(table, func(key, value []byte) error {
			var record T
			if err := store.Decode(value, &record); err != nil {
				return err
			}
			if index != nil {
				// The cursor owns key. Index entries must outlive the transaction.
				*out = append(*out, index(bytes.Clone(key), &record)...)
			}
			return nil
		})
	}
}

func expectedIndex(r *store.Reader, checkAll bool) ([]ixEntry, error) {
	var out []ixEntry
	for _, table := range store.PrimaryTables {
		record, classified := primaryRecords[table]
		if !classified {
			return nil, fmt.Errorf("unclassified storage table %s", table)
		}
		if checkAll || record.indexed {
			if err := record.check(r, table, &out); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

// indexProblems are the differences between the stored indexes and the
// expected ones.
func indexProblems(r *store.Reader) ([]string, error) {
	expected, err := expectedIndex(r, true)
	if err != nil {
		return nil, err
	}
	var problems []string
	for _, table := range store.IndexTables {
		actual, err := r.PrefixRaw(table, nil, nil, store.NoLimit)
		if err != nil {
			return nil, err
		}
		var wanted []ixEntry
		for _, e := range expected {
			if e.table == table {
				wanted = append(wanted, e)
			}
		}
		for _, a := range actual {
			if !slices.ContainsFunc(wanted, func(e ixEntry) bool { return bytes.Equal(e.key, a.Key) && bytes.Equal(e.value, a.Value) }) {
				problems = append(problems, fmt.Sprintf("%s: stale entry %s", table, hex.EncodeToString(a.Key)))
			}
		}
		for _, e := range wanted {
			if !slices.ContainsFunc(actual, func(a store.Raw) bool { return bytes.Equal(e.key, a.Key) && bytes.Equal(e.value, a.Value) }) {
				problems = append(problems, fmt.Sprintf("%s: missing entry %s", table, hex.EncodeToString(e.key)))
			}
		}
	}
	// Two open pull requests of one head and base break the uniqueness the
	// open-pull index enforces.
	seen := map[string]bool{}
	for _, e := range expected {
		if e.table == store.IxOpenPulls {
			if seen[string(e.key)] {
				problems = append(problems, "ix_open_pulls: two open pull requests share a head and base")
			}
			seen[string(e.key)] = true
		}
	}
	return problems, nil
}

// rebuildIndexes drops and rebuilds every derived index.
func rebuildIndexes(w *store.Writer) (int, error) {
	for _, table := range store.IndexTables {
		if err := w.Clear(table); err != nil {
			return 0, err
		}
	}
	expected, err := expectedIndex(&w.Reader, false)
	for _, e := range expected {
		if err == nil {
			err = w.PutRaw(e.table, e.key, e.value)
		}
	}
	return len(expected), err
}

// openOffline opens the database of dataDir for maintenance; ok is false
// when the directory has no data yet, which the server's first start
// creates.
func openOffline(dataDir string, out io.Writer, open func(string, int) (*store.Store, error)) (*store.Store, bool, error) {
	if err := unconverted(Layout(dataDir)); err != nil {
		return nil, false, err
	}
	db := Layout(dataDir).DB()
	if _, err := os.Stat(db); os.IsNotExist(err) {
		fmt.Fprintf(out, "%s has no data yet\n", dataDir)
		return nil, false, nil
	}
	s, err := open(db, 1)
	return s, err == nil, err
}

// Check checks the configuration, the database structure and that every
// index matches the records of dataDir, writing what it found to out.
func Check(dataDir string, out io.Writer) error {
	s, ok, err := openOffline(dataDir, out, store.OpenExisting)
	if !ok {
		return err
	}
	defer s.Close()
	if _, err := LoadConfig("", dataDir); err != nil {
		return err
	}
	if _, err := Layout(dataDir).ownerLanguage(); err != nil {
		return err
	}
	fmt.Fprintln(out, "configuration: ok")
	problems, err := read(s, indexProblems)
	if err != nil {
		return err
	}
	pending, err := read(s, func(r *store.Reader) ([][]byte, error) { return r.PrefixKeys(store.Journal, nil) })
	if err != nil {
		return err
	}
	if err := s.CheckStructure(); err != nil {
		return fmt.Errorf("database structure: %w", err)
	}
	fmt.Fprintln(out, "database structure: ok")
	fmt.Fprintf(out, "pending ref operations: %d (finished or dropped at the next start)\n", len(pending))
	if len(problems) == 0 {
		fmt.Fprintln(out, "indexes: ok")
		_, err := write(s, func(w *store.Writer) (struct{}, error) { return struct{}{}, w.Checked() })
		return err
	}
	for _, p := range problems {
		fmt.Fprintf(out, "index problem: %s\n", p)
	}
	return fmt.Errorf("%d index problem(s); `guildbotics server hub-data reindex` rebuilds the indexes", len(problems))
}

// Reindex rebuilds every derived index of dataDir from the records.
func Reindex(dataDir string, out io.Writer) error {
	s, ok, err := openOffline(dataDir, out, store.Open)
	if !ok {
		return err
	}
	defer s.Close()
	n, err := write(s, rebuildIndexes)
	if err == nil {
		fmt.Fprintf(out, "rebuilt %d index entries\n", n)
	}
	return err
}
