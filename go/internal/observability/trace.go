package observability

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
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

// Trace writes the records of one execution to its workspace's
// diagnostics: the execution's transcript and the index.
type Trace struct {
	Workspace string
	// ID is the trace's id, which names its transcript.
	ID string
	// Source is what started the execution, such as "manual".
	Source string
	// Attributes are what every record of the trace carries: a JSON object,
	// nil for none.
	Attributes jsontext.Value
	// Log takes the records that cannot be written.
	Log *slog.Logger
}

// Failed is how a command ended without finishing, as command.failed says.
type Failed struct {
	ErrorType string
	Code      string
	// Message is the person's message, if any.
	Message *string
}

// NewTraceID is a new trace's id: a random UUID's 32 hexadecimal digits.
func NewTraceID() string {
	id := make([]byte, 16)
	rand.Read(id)
	id[6], id[8] = id[6]&0x0f|0x40, id[8]&0x3f|0x80
	return hex.EncodeToString(id)
}

// RunCommand runs run, the command of the member person, between the
// record that it started and the one that says how it ended: finished when
// run returns nil, failed as run says otherwise, and failed with "panic"
// when it panics, which then goes on.
func (t Trace) RunCommand(command, person string, run func() *Failed) *Failed {
	started := object{{"command", command}, {"person", person}}
	t.record("command.started", command, person, started)
	ended := false
	defer func() {
		if !ended {
			p := recover()
			t.record("command.failed", command, person, append(started, member{"error_type", "panic"}, member{"code", ""}))
			if p != nil {
				panic(p)
			}
		}
	}()
	failed := run()
	ended = true
	if failed == nil {
		t.record("command.finished", command, person, started)
		return nil
	}
	payload := append(started, member{"error_type", failed.ErrorType}, member{"code", failed.Code})
	if failed.Message != nil {
		payload = append(payload, member{"message", *failed.Message})
	}
	t.record("command.failed", command, person, payload)
	return failed
}

// Output records the text a command returned, unless it is empty, before
// the command's end is recorded.
func (t Trace) Output(command, person, output string) {
	if output != "" {
		t.record("command.output", command, person, object{{"output", output}})
	}
}

// member is one member of a JSON object, which keeps its members' order.
type member struct {
	key   string
	value any
}

type object []member

func (o object) MarshalJSONTo(enc *jsontext.Encoder) error {
	if err := enc.WriteToken(jsontext.BeginObject); err != nil {
		return err
	}
	for _, m := range o {
		if err := enc.WriteToken(jsontext.String(m.key)); err != nil {
			return err
		}
		if err := json.MarshalEncode(enc, m.value); err != nil {
			return err
		}
	}
	return enc.WriteToken(jsontext.EndObject)
}

// get is the value of key.
func (o object) get(key string) any {
	if i := slices.IndexFunc(o, func(m member) bool { return m.key == key }); i >= 0 {
		return o[i].value
	}
	return nil
}

const (
	// indexMaxBytes is the size at which the index is rewritten with its
	// newest indexRetained records.
	indexMaxBytes = 8 << 20
	indexRetained = 5000
	// maxSessionID is the longest trace id that names its transcript as it is.
	maxSessionID = 180
)

// indexed are the event types the index holds besides the pointers.
var indexed = []string{"command.started", "command.finished", "command.failed"}

// finishedBoundaries are the records that count what their execution recorded.
var finishedBoundaries = []string{"command.finished", "command.failed"}

// writing makes each record of this process one write: whether a transcript
// exists and what it counts at its end stay as the write found them.
var writing sync.Mutex

func (t Trace) record(eventType, command, person string, payload object) {
	kind := "event"
	if eventType == "command.output" {
		kind = "io"
	}
	attributes := t.Attributes
	if attributes == nil {
		attributes = jsontext.Value("{}")
	}
	record := object{
		{"kind", kind}, {"type", eventType}, {"trace_id", t.ID},
		{"span_id", nil}, {"parent_id", nil}, {"call_id", nil}, {"span", ""},
		{"source", t.Source}, {"person_id", person}, {"command", command}, {"workflow", ""},
		{"attributes", attributes}, {"payload", payload},
		{"timestamp", base.FormatRFC3339Opts(time.Now(), base.FractionMicros, false)},
	}
	if err := t.write(record); err != nil {
		t.Log.Warn("cannot write a diagnostics record", "error", err)
	}
}

func (t Trace) write(record object) error {
	writing.Lock()
	defer writing.Unlock()
	return t.route(record)
}

func (t Trace) route(record object) error {
	run := filepath.Join(t.Workspace, ".guildbotics", "local", "run")
	name := safeID(t.ID) + ".jsonl"
	transcript := filepath.Join(run, "sessions", name)
	var index []object
	if _, err := os.Stat(transcript); errors.Is(err, fs.ErrNotExist) {
		index = append(index, pointer(record, "sessions/"+name))
	} else if err != nil {
		return err
	}
	eventType := record.get("type").(string)
	if slices.Contains(finishedBoundaries, eventType) {
		counted, err := counts(transcript, record)
		if err != nil {
			return err
		}
		// The end's payload goes last, as gb-observability rewrites it.
		at := slices.IndexFunc(record, func(m member) bool { return m.key == "payload" })
		payload := append(record[at].value.(object), counted...)
		record = append(slices.Delete(record, at, at+1), member{"payload", payload})
	}
	if err := appendRecords(transcript, record); err != nil {
		return err
	}
	if slices.Contains(indexed, eventType) {
		index = append(index, record)
	}
	return writeIndex(filepath.Join(run, "diagnostics.jsonl"), index)
}

// pointer is the index's record that a trace's transcript exists and where.
func pointer(record object, path string) object {
	// The record's attributes in their own order, and where the transcript is.
	attributes := object{}
	dec := jsontext.NewDecoder(bytes.NewReader(record.get("attributes").(jsontext.Value)))
	if token, err := dec.ReadToken(); err == nil && token.Kind() == '{' {
		for dec.PeekKind() == '"' {
			key, _ := dec.ReadToken()
			name := key.String() // ReadValue voids the token.
			value, err := dec.ReadValue()
			if err != nil {
				break
			}
			attributes = append(attributes, member{name, value.Clone()})
		}
	}
	attributes = append(attributes, member{"session.path", path})
	return object{
		{"kind", "event"}, {"type", "session.pointer"}, {"timestamp", record.get("timestamp")},
		{"trace_id", record.get("trace_id")}, {"span_id", nil}, {"parent_id", nil}, {"call_id", nil},
		{"span", ""}, {"source", record.get("source")}, {"person_id", record.get("person_id")},
		{"command", record.get("command")}, {"workflow", record.get("workflow")},
		{"attributes", attributes}, {"payload", object{{"path", path}}},
	}
}

// counts are what an execution's records add up to, its end included.
func counts(transcript string, end object) (object, error) {
	lines, err := readLines(transcript)
	if err != nil {
		return nil, err
	}
	var events, logs, errs int
	spans := map[string]bool{}
	add := func(kind, eventType, level, span string) {
		switch kind {
		case "event":
			events++
			if strings.HasSuffix(eventType, ".failed") {
				errs++
			}
		case "log":
			logs++
			if level := strings.ToUpper(level); level == "ERROR" || level == "CRITICAL" {
				errs++
			}
		}
		if span != "" {
			spans[span] = true
		}
	}
	for _, line := range lines {
		var record map[string]jsontext.Value
		_ = json.Unmarshal(line, &record)
		add(text(record["kind"]), text(record["type"]), text(record["level"]), text(record["span_id"]))
	}
	add("event", end.get("type").(string), "", "")
	return object{{"event_count", events}, {"log_count", logs}, {"error_count", errs}, {"span_count", len(spans)}}, nil
}

// text is a field as a string, empty when absent, null or false.
func text(value jsontext.Value) string {
	switch value.Kind() {
	case 0, 'n', 'f':
		return ""
	case '"':
		var s string
		_ = json.Unmarshal(value, &s)
		return s
	}
	compact := value.Clone()
	_ = compact.Compact()
	return string(compact)
}

// safeID is the transcript's name of a trace: its id where that is a plain
// name, else the id's SHA-256.
func safeID(id string) string {
	var cleaned strings.Builder
	replaced := false
	for _, c := range id {
		if c < 0x80 && (c == '_' || c == '.' || c == '-' || '0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z') {
			cleaned.WriteRune(c)
			replaced = false
		} else if !replaced {
			cleaned.WriteByte('-')
			replaced = true
		}
	}
	name := strings.Trim(cleaned.String(), ".-")
	if name != "" && len(name) <= maxSessionID {
		return name
	}
	digest := sha256.Sum256([]byte(id))
	return hex.EncodeToString(digest[:])
}

func appendRecords(path string, records ...object) error {
	if len(records) == 0 {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		return err
	}
	var data []byte
	for _, record := range records {
		line, err := json.Marshal(record)
		if err != nil {
			return err
		}
		data = append(append(data, line...), '\n')
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o666)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	if closed := file.Close(); err == nil {
		err = closed
	}
	return err
}

// writeIndex appends to the index, rewriting it with its newest records once
// it has grown to its limit. The rewrite keeps the file, so a reader holding
// a position in it relocates rather than replays it.
func writeIndex(path string, records []object) error {
	if info, err := os.Stat(path); err != nil || info.Size() < indexMaxBytes || len(records) == 0 {
		return appendRecords(path, records...)
	}
	kept, err := readLines(path)
	if err != nil {
		return err
	}
	for _, record := range records {
		line, err := json.Marshal(record)
		if err != nil {
			return err
		}
		kept = append(kept, line)
	}
	var data []byte
	for _, line := range kept[max(0, len(kept)-indexRetained):] {
		data = append(append(data, line...), '\n')
	}
	return os.WriteFile(path, data, 0o666)
}

// readLines are the lines of a JSONL file that are JSON objects, compacted.
func readLines(path string) ([]jsontext.Value, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var lines []jsontext.Value
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(nil, len(data)+1)
	for scanner.Scan() {
		line := jsontext.Value(bytes.Clone(scanner.Bytes()))
		if line.Kind() == '{' && line.Compact() == nil {
			lines = append(lines, line)
		}
	}
	return lines, nil
}
