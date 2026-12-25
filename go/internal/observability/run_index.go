package observability

// This device's index of the task-run records. It only narrows which records
// a read opens: every decision is still made from the records.
//
// The index is a journal under `local/cache`, rebuilt from the records when
// it is missing, unreadable or of another version. It is written only under
// the workspace's shared-write lock, which every save of a record already
// holds: a rebuild cannot interleave with a save, and the cache adds no lock
// of its own that could stop a save. A save appends to it rather than
// rewriting it: before the record is written, a line saying the run must be
// opened for every question; after, the run's new keys. A save that stops
// between the two leaves the first, so a candidate is never missed, only
// added. A run directory the index does not name (one written by a writer
// that does not keep the index) is opened for every question.

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"guildbotics/go/internal/base"
)

// journalVersion is the version of the journal's lines; another version is
// rebuilt.
const journalVersion = 1

// runKeys is what the reads ask of a run, copied from its record.
type runKeys struct {
	Member   string       `json:"member"`
	Identity WorkIdentity `json:"identity"`
	Started  string       `json:"started"`
	Finished *string      `json:"finished"`
	Running  bool         `json:"running"`
}

// UnmarshalJSONFrom reads keys as serde reads them: an identity or a finish
// may be null or absent.
func (k *runKeys) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	type plain runKeys
	return decodeRecord(dec, (*plain)(k), false, "member", "started", "running")
}

// journalHeader is the journal's first line.
type journalHeader struct {
	Version uint64 `json:"version"`
}

// journalEntry is a line of the journal after the header; Keys nil opens the
// run for every question.
type journalEntry struct {
	ID   string   `json:"id"`
	Keys *runKeys `json:"keys"`
}

func keysOf(r RunRecord) runKeys {
	return runKeys{Member: r.MemberID, Identity: r.WorkIdentity, Started: r.StartedAt,
		Finished: r.FinishedAt, Running: r.Status == Running}
}

func (k runKeys) equal(o runKeys) bool {
	return k.Member == o.Member && k.Identity.same(o.Identity) && k.Started == o.Started &&
		(k.Finished == nil) == (o.Finished == nil) && (k.Finished == nil || *k.Finished == *o.Finished) &&
		k.Running == o.Running
}

type questionKind int

const (
	// betweenQuestion: its record overlaps the window, as RecordsBetween judges.
	betweenQuestion questionKind = iota
	// workQuestion: it is this member's run of this work.
	workQuestion
	// memberQuestion: it is this member's run.
	memberQuestion
	// runningQuestion: it is still running.
	runningQuestion
)

// question is what a read asks; a run whose keys are unknown answers every
// one.
type question struct {
	kind       questionKind
	start, end time.Time
	member     string
	identity   map[string]string
}

func (q question) answers(keys runKeys) bool {
	switch q.kind {
	case betweenQuestion:
		started, ok := parseRFC3339(keys.Started)
		if !ok || started.After(q.end) {
			return false
		}
		if keys.Finished == nil {
			return true
		}
		finished, ok := parseRFC3339(*keys.Finished)
		return !ok || !finished.Before(q.start)
	case workQuestion:
		return keys.Member == q.member && keys.Identity.same(q.identity)
	case memberQuestion:
		return keys.Member == q.member
	}
	return keys.Running
}

type runIndex struct {
	workspace string
	// records is the records' directory, `state/task-runs`.
	records string
	// dir is the journal's directory, `local/cache/task-runs`.
	dir string
}

// journal is the journal read: each run's last line (nil keys: open it for
// every question), and how many lines it took.
type journal struct {
	runs  map[string]*runKeys
	lines int
}

func openRunIndex(workspace string) runIndex {
	return runIndex{workspace: workspace, records: filepath.Join(workspace, ".guildbotics/state/task-runs"),
		dir: filepath.Join(workspace, ".guildbotics/local/cache/task-runs")}
}

func (x runIndex) journalPath() string {
	return filepath.Join(x.dir, "index.jsonl")
}

// candidates is the ids of the runs whose record may answer q. A run
// directory the index does not know is always one of them. A caller holding
// the workspace's shared-write lock passes its writer; any other takes the
// lock to rebuild the journal.
func (x runIndex) candidates(q question, writer *base.Writer) ([]string, error) {
	j, ok := x.read()
	if !ok || j.lines > 2*len(j.runs)+1024 {
		// Too many superseded lines: write each run's last one only. A cache
		// that cannot hold a journal is not rebuilt into on every read, under
		// the lock the saves wait for.
		var err error
		switch {
		case !x.usable():
			err = errors.New("the cache cannot hold a journal")
		case writer != nil:
			j, err = x.rebuild(writer)
		default:
			err = base.NewSharedWrites(x.workspace, "").Transaction(func(w *base.Writer) error {
				j, err = x.rebuild(w)
				return err
			})
		}
		if err != nil {
			// Without an index every run is a candidate, as in a full scan.
			slog.Warn("cannot rebuild the index of the task runs: " + err.Error())
			j = journal{runs: map[string]*runKeys{}}
		}
	}
	// Deciding on work, and recovering it, fails when the records cannot be
	// listed, as the full scan of Records did; the screens' reads skip them.
	var dirs []string
	var err error
	switch q.kind {
	case workQuestion, memberQuestion:
		dirs, err = children(x.records)
	case runningQuestion:
		dirs, err = childrenInside(x.workspace, x.records)
	default:
		dirs = readableChildren(x.records)
	}
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, dir := range dirs {
		id := filepath.Base(dir)
		if keys, known := j.runs[id]; known && keys != nil && !q.answers(*keys) {
			continue
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// inside is whether the journal is the workspace's own. One a link leads
// outside to is neither read nor changed, as if the cache could not hold it.
func (x runIndex) inside() bool {
	return base.CheckInside(x.workspace, x.journalPath()) == nil
}

// usable is whether the cache can hold a journal at all.
func (x runIndex) usable() bool {
	if !x.inside() {
		return false
	}
	if os.MkdirAll(x.dir, 0o777) != nil {
		return false
	}
	info, err := os.Stat(x.journalPath())
	return err != nil || !info.IsDir()
}

// read is the journal as it is, or false when it must be rebuilt: missing,
// unreadable, damaged or of another version.
func (x runIndex) read() (journal, bool) {
	if !x.inside() {
		return journal{}, false
	}
	data, err := os.ReadFile(x.journalPath())
	if err != nil {
		return journal{}, false
	}
	return parseJournal(data)
}

// rebuild writes the journal anew from the records, or from the journal
// itself when it is still readable and only long, under the lock writer
// holds.
func (x runIndex) rebuild(writer *base.Writer) (journal, error) {
	if err := writer.Check(x.records); err != nil {
		return journal{}, err
	}
	// The writer may hold the identity's root too, whose files are no records
	// of the workspace: not even their names belong in its journal.
	if err := base.CheckInside(x.workspace, x.records); err != nil {
		return journal{}, err
	}
	j, ok := x.read()
	runs := j.runs
	if !ok {
		runs = map[string]*runKeys{}
		for _, dir := range readableChildren(x.records) {
			path := filepath.Join(dir, "result.json")
			if base.CheckInside(x.workspace, path) != nil {
				// Not indexed, so the read that opens it judges it.
				continue
			}
			data, present, err := base.ReadIfPresent(path)
			if err == nil && !present {
				continue
			}
			// A record that cannot be read stays a candidate of every
			// question rather than an apparent absence.
			var keys *runKeys
			if err == nil {
				if record, err := ParseRunRecord(data); err == nil {
					k := keysOf(record)
					keys = &k
				}
			}
			runs[filepath.Base(dir)] = keys
		}
	}
	ids := make([]string, 0, len(runs))
	for id := range runs {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var text strings.Builder
	text.WriteString(encodeLine(journalHeader{Version: journalVersion}))
	for _, id := range ids {
		text.WriteString(journalLine(id, runs[id]))
	}
	if err := base.AtomicWrite(x.journalPath(), []byte(text.String())); err != nil {
		return journal{}, err
	}
	return journal{runs: runs, lines: len(runs) + 1}, nil
}

// save runs write, the save of run id's record, which leaves it with keys.
// The caller holds the workspace's shared-write lock, as the writer of the
// record. A journal not there yet (or a cache that cannot hold one) is left
// to be rebuilt from the records.
func (x runIndex) save(id string, keys runKeys, write func() error) error {
	path := x.journalPath()
	if !isFile(path) || !x.inside() {
		return write()
	}
	if err := appendLine(path, journalLine(id, nil), true); err != nil {
		// An index that cannot learn of the save must not answer with the
		// run's old keys: it is dropped, and rebuilt by a later read.
		if err := forget(path, err); err != nil {
			return err
		}
		return write()
	}
	if err := write(); err != nil {
		return err
	}
	// The record is saved: without this line its run stays a candidate of
	// every question, which costs a read, not an answer.
	if err := appendLine(path, journalLine(id, &keys), false); err != nil {
		slog.Warn(fmt.Sprintf("cannot index task run %s: %v", id, err))
	}
	return nil
}

func appendLine(path, line string, durable bool) error {
	file, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND, 0)
	if err != nil {
		return err
	}
	defer file.Close()
	// A line cut short by a stop goes on its own, not into this one.
	end, err := file.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	if end > 0 {
		last := make([]byte, 1)
		if _, err := file.ReadAt(last, end-1); err != nil {
			return err
		}
		if last[0] != '\n' {
			line = "\n" + line
		}
	}
	if _, err := file.WriteString(line); err != nil {
		return err
	}
	if durable {
		// On disk before the record it stands for is.
		return file.Sync()
	}
	return nil
}

// discard forgets the journal after the records were changed without it,
// under the lock writer holds: no rebuild runs meanwhile.
func (x runIndex) discard(writer *base.Writer) error {
	if err := writer.Check(x.records); err != nil {
		return err
	}
	path := x.journalPath()
	if !x.inside() {
		return nil
	}
	if err := os.Remove(path); err != nil && isFile(path) {
		return err
	}
	return nil
}

// forget drops the journal at path that could not learn of a save. A save
// fails only when the journal can neither learn of it nor be dropped.
func forget(path string, cause error) error {
	slog.Warn("cannot keep the index of the task runs: " + cause.Error())
	if err := os.Remove(path); err != nil && isFile(path) {
		return fmt.Errorf("the index of the task runs is out of date: %w", err)
	}
	return nil
}

func journalLine(id string, keys *runKeys) string {
	return encodeLine(journalEntry{ID: id, Keys: keys})
}

func encodeLine(v any) string {
	// An identity's members in order, as a BTreeMap writes them.
	data, err := base.EncodeJSON(v, json.Deterministic(true))
	if err != nil {
		panic(err) // Only strings, maps of strings and booleans reach here.
	}
	return string(data) + "\n"
}

// parseJournal is a journal whose every complete line reads, under this
// version's header. The last line, without its newline, was being written:
// it is left out.
func parseJournal(data []byte) (journal, bool) {
	lines := bytes.Split(data, []byte("\n"))
	lines = lines[:len(lines)-1]
	if len(lines) == 0 {
		return journal{}, false
	}
	var header journalHeader
	if err := base.DecodeJSON(lines[0], &header); err != nil || header.Version != journalVersion {
		return journal{}, false
	}
	runs := map[string]*runKeys{}
	for _, line := range lines[1:] {
		var entry journalEntry
		if err := base.DecodeJSON(line, &entry, json.RejectUnknownMembers(true)); err != nil {
			return journal{}, false
		}
		runs[entry.ID] = entry.Keys
	}
	return journal{runs: runs, lines: len(lines)}, true
}
