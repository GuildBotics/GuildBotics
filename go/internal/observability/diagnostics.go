package observability

// The diagnostics records of a workspace, written as the Python version
// writes them (`guildbotics/observability/diagnostics_store.py`,
// `session_transcripts.py`), so that either version reads what the other
// wrote: every record of a trace in its transcript
// (`.guildbotics/local/run/sessions/<trace>.jsonl`), and the index
// (`.guildbotics/local/run/diagnostics.jsonl`) holding a pointer to each
// transcript and the records the execution list is built from.

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"guildbotics/go/internal/base"
)

// indexMaxBytes is the size at which the index is rewritten with its newest
// records only.
const indexMaxBytes = 8 * 1024 * 1024

// indexRetained is how many records a rewritten index keeps.
const indexRetained = 5000

const maxSessionIDLength = 180

// indexEventTypes are the events the index holds besides the pointers: the
// boundaries of executions and what the execution list reads of them.
var indexEventTypes = []string{
	"command.started",
	"command.finished",
	"command.failed",
	"command.deferred",
	"member.command.started",
	"member.command.finished",
	"member.command.failed",
	"diagnostics.completed",
	"verify.completed",
	"span.finished",
	"span.failed",
	"events.failed",
	"events.running",
	"scheduler.failed",
	"scheduler.running",
	"scheduler.worker.failed",
	"workflow.completed",
	"workflow.completion_missing",
	"chat_dispatch.retry_scheduled",
	"chat_dispatch.abandoned",
	"workflow.rate_limited",
	"credential.failed",
	"credential.verified",
	"target.recorded",
	"session.pointer",
}

// finishedBoundaries are the events that end an execution, which carry its
// final counts.
var finishedBoundaries = []string{
	"command.finished",
	"command.failed",
	"command.deferred",
	"member.command.finished",
	"member.command.failed",
	"system.finished",
}

// Recorder writes the diagnostics of every workspace of a process: one
// record at a time, so deciding whether a transcript exists and counting it
// at an end share the span of the write. It also holds each workspace's
// system session. Make one per process with NewRecorder.
type Recorder struct {
	log     *slog.Logger
	writing sync.Mutex
	// systems is each workspace's active system session record, by its
	// sessions directory; guarded by writing.
	systems map[string]map[string]any
}

// NewRecorder is a process's recorder, which logs the records it cannot
// write to log.
func NewRecorder(log *slog.Logger) *Recorder {
	return &Recorder{log: log, systems: map[string]map[string]any{}}
}

// Diagnostics is the diagnostics records of one workspace.
type Diagnostics struct {
	recorder  *Recorder
	workspace string
	index     string
	sessions  string
}

// Diagnostics is the diagnostics records of the workspace.
func (r *Recorder) Diagnostics(workspace string) Diagnostics {
	run := filepath.Join(workspace, ".guildbotics", "local", "run")
	return Diagnostics{recorder: r, workspace: workspace,
		index: filepath.Join(run, "diagnostics.jsonl"), sessions: filepath.Join(run, "sessions")}
}

// lock holds the process's writing lock until the returned function runs.
func (d Diagnostics) lock() func() {
	d.recorder.writing.Lock()
	return d.recorder.writing.Unlock
}

// system is the workspace's active system session record, nil when there
// is none; the caller holds the writing lock.
func (d Diagnostics) system() map[string]any {
	return d.recorder.systems[d.sessions]
}

// Record records record, a record of the trace it names. A record that
// cannot be written is logged rather than failing what it records, as in
// the Python version.
func (d Diagnostics) Record(record map[string]any) {
	unlock := d.lock()
	err := d.route(cloneObject(record))
	unlock()
	if err != nil {
		d.recorder.log.Warn("cannot write a diagnostics record: " + err.Error())
	}
}

// Event reads a domain event from its own trace, preserving the original
// terminal payload; nil when there is none.
func (d Diagnostics) Event(traceID, eventType string) (map[string]any, error) {
	defer d.lock()()
	records, err := readRecords(filepath.Join(d.sessions, safeID(traceID)+".jsonl"))
	if err != nil {
		return nil, err
	}
	for _, record := range records {
		if eqStr(record["type"], eventType) {
			return record, nil
		}
	}
	return nil, nil
}

// RecordOnce checks the full durable transcript and appends under the same
// writer lock: false when the trace already has an event of the type.
func (d Diagnostics) RecordOnce(record map[string]any) (bool, error) {
	defer d.lock()()
	record = cloneObject(record)
	path := filepath.Join(d.sessions, safeID(text(record, "trace_id"))+".jsonl")
	existing, err := readRecords(path)
	if err != nil {
		return false, err
	}
	for _, found := range existing {
		if !equal(found["type"], record["type"]) {
			continue
		}
		// A prior append may have succeeded before its derivative index write failed.
		if belongsInIndex(found) {
			indexed, err := readRecords(d.index)
			if err != nil {
				return false, err
			}
			present := false
			for _, r := range indexed {
				present = present || equal(r, found)
			}
			if !present {
				if err := d.writeIndex([]map[string]any{found}); err != nil {
					return false, err
				}
			}
		}
		return false, nil
	}
	return true, d.route(record)
}

func (d Diagnostics) route(record map[string]any) error {
	traceID := text(record, "trace_id")
	if traceID == "" {
		if session := d.system(); session != nil {
			name := asText(get(session, "attributes", "system_session_id"))
			path := filepath.Join(d.sessions, name+".jsonl")
			if err := finalCounts(record, path); err != nil {
				return err
			}
			if err := d.append(path, record); err != nil {
				return err
			}
		}
		if belongsInIndex(record) {
			return d.writeIndex([]map[string]any{record})
		}
		return nil
	}
	name := safeID(traceID) + ".jsonl"
	transcript := filepath.Join(d.sessions, name)
	var indexed []map[string]any
	if _, err := os.Stat(transcript); err != nil {
		indexed = append(indexed, pointer(record, "sessions/"+name))
	}
	if err := finalCounts(record, transcript); err != nil {
		return err
	}
	if err := d.append(transcript, record); err != nil {
		return err
	}
	if belongsInIndex(record) {
		indexed = append(indexed, record)
	}
	return d.writeIndex(indexed)
}

// StartSystemSession opens the one process-wide system transcript of the
// workspace, shared by instances.
func (d Diagnostics) StartSystemSession(serviceRunID string) error {
	defer d.lock()()
	if d.system() != nil {
		return nil
	}
	now := time.Now().UTC()
	id := "system-" + base.FormatUTC(now, "20060102T150405.000000Z") + "-" + newID()
	path := "sessions/" + id + ".jsonl"
	record := map[string]any{
		"kind": "event", "type": "system.started", "timestamp": rfc3339Micros(now, true),
		"trace_id": nil, "span_id": nil, "parent_id": nil, "call_id": nil, "span": "",
		"source": "system", "person_id": "", "command": "", "workflow": "",
		"attributes": map[string]any{"system_session_id": id, "service_run_id": serviceRunID, "session.path": path},
		"payload":    map[string]any{"path": path},
	}
	if err := d.append(filepath.Join(d.sessions, id+".jsonl"), record); err != nil {
		return err
	}
	if err := d.writeIndex([]map[string]any{record}); err != nil {
		return err
	}
	d.recorder.systems[d.sessions] = record
	return nil
}

// SystemTraceID is the active system transcript, using the same ID exposed
// by trace reads; false when there is none.
func (d Diagnostics) SystemTraceID() (string, bool) {
	defer d.lock()()
	id, ok := asString(get(d.system(), "attributes", "system_session_id"))
	return "system:" + id, ok
}

// FinishSystemSession ends the active system transcript with its counts.
func (d Diagnostics) FinishSystemSession() error {
	defer d.lock()()
	record := d.system()
	delete(d.recorder.systems, d.sessions)
	if record == nil {
		return nil
	}
	record = cloneObject(record)
	record["type"] = "system.finished"
	record["timestamp"] = rfc3339Micros(time.Now().UTC(), true)
	id := asText(get(record, "attributes", "system_session_id"))
	path := filepath.Join(d.sessions, id+".jsonl")
	if err := finalCounts(record, path); err != nil {
		return err
	}
	if err := d.append(path, record); err != nil {
		return err
	}
	return d.writeIndex([]map[string]any{record})
}

// PruneTranscripts deletes transcripts older than retention; never the
// active system session or the index.
func (d Diagnostics) PruneTranscripts(now time.Time, retention time.Duration) ([]string, error) {
	defer d.lock()()
	active := ""
	if id, ok := asString(get(d.system(), "attributes", "system_session_id")); ok {
		active = filepath.Join(d.sessions, id+".jsonl")
	}
	if err := base.CheckInside(d.workspace, d.sessions); err != nil {
		return nil, err
	}
	paths, err := children(d.sessions)
	if err != nil {
		return nil, err
	}
	var deleted []string
	for _, path := range paths {
		if path == active || !hasExtension(path, "jsonl") {
			continue
		}
		info, err := os.Stat(path)
		if err == nil && now.Sub(info.ModTime()) > retention && os.Remove(path) == nil {
			deleted = append(deleted, path)
		}
	}
	return deleted, nil
}

// writeIndex appends to the index, rewriting it with its newest records
// once it has grown to its limit. The rewrite keeps the file, so a reader
// holding a position in it relocates rather than replays it.
func (d Diagnostics) writeIndex(records []map[string]any) error {
	if len(records) == 0 {
		return nil
	}
	if err := base.CheckInside(d.workspace, d.index); err != nil {
		return err
	}
	if info, err := os.Stat(d.index); err != nil || info.Size() < indexMaxBytes {
		return d.append(d.index, records...)
	}
	kept, err := readRecords(d.index)
	if err != nil {
		return err
	}
	kept = append(kept, records...)
	var b strings.Builder
	for _, record := range kept[max(0, len(kept)-indexRetained):] {
		b.WriteString(compact(record) + "\n")
	}
	return os.WriteFile(d.index, []byte(b.String()), 0o666)
}

func belongsInIndex(record map[string]any) bool {
	kind := text(record, "type")
	return text(record, "kind") == "event" && (slices.Contains(indexEventTypes, kind) || strings.HasPrefix(kind, "system."))
}

func finalCounts(record map[string]any, transcript string) error {
	if !slices.Contains(finishedBoundaries, text(record, "type")) {
		return nil
	}
	existing, err := readRecords(transcript)
	if err != nil {
		return err
	}
	var c counts
	for _, r := range existing {
		c.add(r)
	}
	c.add(record)
	payload, ok := record["payload"].(map[string]any)
	if !ok {
		payload = map[string]any{}
	}
	payload = cloneObject(payload)
	payload["event_count"] = c.events
	payload["log_count"] = c.logs
	payload["error_count"] = c.errors
	payload["span_count"] = uint64(len(c.spans))
	record["payload"] = payload
	return nil
}

// pointer is the index's record that a trace's transcript exists and where.
func pointer(record map[string]any, path string) map[string]any {
	attributes, ok := record["attributes"].(map[string]any)
	if !ok {
		attributes = map[string]any{}
	}
	attributes = cloneObject(attributes)
	attributes["session.path"] = path
	return map[string]any{
		"kind": "event", "type": "session.pointer", "timestamp": text(record, "timestamp"),
		"trace_id": text(record, "trace_id"), "span_id": nil, "parent_id": nil, "call_id": nil, "span": "",
		"source": text(record, "source"), "person_id": text(record, "person_id"),
		"command": text(record, "command"), "workflow": text(record, "workflow"),
		"attributes": attributes, "payload": map[string]any{"path": path},
	}
}

// counts is what an execution's records add up to, as its end records them.
type counts struct {
	events, logs, errors uint64
	spans                map[string]bool
}

func (c *counts) add(record map[string]any) {
	switch text(record, "kind") {
	case "event":
		c.events++
		if strings.HasSuffix(text(record, "type"), ".failed") {
			c.errors++
		}
	case "log":
		c.logs++
		if level := strings.ToUpper(text(record, "level")); level == "ERROR" || level == "CRITICAL" {
			c.errors++
		}
	}
	if span := text(record, "span_id"); span != "" {
		if c.spans == nil {
			c.spans = map[string]bool{}
		}
		c.spans[span] = true
	}
}

// text is a field as a string, empty when absent or null, as `str(x or "")`
// reads it.
func text(record map[string]any, key string) string {
	switch v := record[key].(type) {
	case string:
		return v
	case nil:
		return ""
	case bool:
		if !v {
			return ""
		}
	}
	return compact(record[key])
}

// safeID is the transcript's file name of a trace: its id where that is a
// plain name, else the id's SHA-256.
func safeID(id string) string {
	var cleaned strings.Builder
	replaced := false
	for _, c := range id {
		if c < 0x80 && (c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("_.-", c)) {
			cleaned.WriteRune(c)
			replaced = false
		} else if !replaced {
			cleaned.WriteByte('-')
			replaced = true
		}
	}
	name := strings.Trim(cleaned.String(), ".-")
	if name != "" && len(name) <= maxSessionIDLength {
		return name
	}
	return sha256Hex([]byte(id))
}

func (d Diagnostics) append(path string, records ...map[string]any) error {
	if err := base.CheckInside(d.workspace, path); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		return err
	}
	var b strings.Builder
	for _, record := range records {
		b.WriteString(compact(record) + "\n")
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o666)
	if err != nil {
		return err
	}
	_, err = file.WriteString(b.String())
	if closed := file.Close(); err == nil {
		err = closed
	}
	return err
}

// readRecords is the records of a JSONL file, skipping lines that are not
// JSON objects.
func readRecords(path string) ([]map[string]any, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var records []map[string]any
	for _, line := range lines(base.UTF8Lossy(data)) {
		if value, err := base.ParseJSON([]byte(line)); err == nil {
			if record, ok := value.(map[string]any); ok {
				records = append(records, record)
			}
		}
	}
	return records, nil
}
