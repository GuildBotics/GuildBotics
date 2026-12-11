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

// expectedIndex is every index entry the primary tables imply.
func expectedIndex(r *store.Reader) ([]ixEntry, error) {
	var out []ixEntry
	pullOwner := func(key []byte, kinds string) string {
		parts, ok := store.DecodeKey(key, kinds)
		if !ok {
			return ""
		}
		return fmt.Sprintf("pull:%s:%d", parts[0].Str, parts[1].Num)
	}
	return out, errors.Join(
		indexed(r, store.Tokens, &out, func(_ []byte, x *Token) []ixEntry { return tokenIndex(x) }),
		indexed(r, store.Repos, &out, func(_ []byte, x *Repo) []ixEntry { return repoIndex(x) }),
		indexed(r, store.Workspaces, &out, func(_ []byte, x *Workspace) []ixEntry { return workspaceIndex(x) }),
		indexed(r, store.Tickets, &out, func(_ []byte, x *Ticket) []ixEntry { return ticketIndex(x) }),
		indexed(r, store.Pulls, &out, func(_ []byte, x *Pull) []ixEntry { return pullIndex(x) }),
		indexed(r, store.Comments, &out, func(k []byte, x *Comment) []ixEntry { return commentIndex(x, k) }),
		indexed(r, store.Reviews, &out, func(k []byte, x *Review) []ixEntry {
			return entryIndex(x.ID, "review", pullOwner(k, "suu"), k)
		}),
		indexed(r, store.Inline, &out, func(k []byte, x *InlineComment) []ixEntry {
			return entryIndex(x.ID, "inline", pullOwner(k, "suuu"), k)
		}),
		indexed(r, store.Idempotency, &out, func(k []byte, x *IdempotencyRecord) []ixEntry {
			parts, ok := store.DecodeKey(k, "ss")
			if !ok {
				return nil
			}
			return idempotencyIndex(parts[0].Str, parts[1].Str, x)
		}),
		ciExpectedIndex(r, &out),
	)
}

// indexed adds to out the index entries of every record of table.
func indexed[T any](r *store.Reader, table store.Table, out *[]ixEntry, index func(key []byte, x *T) []ixEntry) error {
	entries, err := r.PrefixRaw(table, nil, nil, store.NoLimit)
	for _, e := range entries {
		var x T
		if err != nil {
			break
		}
		if err = store.Decode(e.Value, &x); err == nil {
			*out = append(*out, index(e.Key, &x)...)
		}
	}
	return err
}

// indexProblems are the differences between the stored indexes and the
// expected ones.
func indexProblems(r *store.Reader) ([]string, error) {
	expected, err := expectedIndex(r)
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
	expected, err := expectedIndex(&w.Reader)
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
func openOffline(dataDir string, out io.Writer) (*store.Store, bool, error) {
	if err := unconverted(Layout(dataDir)); err != nil {
		return nil, false, err
	}
	db := Layout(dataDir).DB()
	if _, err := os.Stat(db); os.IsNotExist(err) {
		fmt.Fprintf(out, "%s has no data yet\n", dataDir)
		return nil, false, nil
	}
	s, err := store.Open(db, 1)
	return s, err == nil, err
}

// Check checks the configuration, the database structure and that every
// index matches the records of dataDir, writing what it found to out.
func Check(dataDir string, out io.Writer) error {
	s, ok, err := openOffline(dataDir, out)
	if !ok {
		return err
	}
	defer s.Close()
	if _, err := LoadConfig("", dataDir); err != nil {
		return err
	}
	fmt.Fprintln(out, "configuration: ok")
	if err := s.Read(func(r *store.Reader) error {
		_, verificationErr := store.PrefixAll[verification](r, store.CIVerifications, nil)
		_, releaseErr := store.PrefixAll[releaseState](r, store.CIReleases, nil)
		_, pointsErr := store.PrefixAll[[]releaseNote](r, store.CIReleasePoints, nil)
		_, repairErr := store.PrefixAll[repairPending](r, store.RepairPending, nil)
		return errors.Join(verificationErr, releaseErr, pointsErr, repairErr)
	}); err != nil {
		return err
	}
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
	s, ok, err := openOffline(dataDir, out)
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
