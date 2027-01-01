package observability

// The task-run journal. Completion authorization remains with the member
// capability; this store owns persistence and execution lifecycle only.

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/sampling"
)

// ExecutionMode is who started a run.
type ExecutionMode string

const (
	Autonomous    ExecutionMode = "autonomous"
	UserInitiated ExecutionMode = "user_initiated"
	Remote        ExecutionMode = "remote"
)

// UnmarshalJSONFrom reads one of the modes.
func (m *ExecutionMode) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	return variant(dec, m, Autonomous, UserInitiated, Remote)
}

// RunState is where a run stands.
type RunState string

const (
	Running       RunState = "running"
	Succeeded     RunState = "succeeded"
	Failed        RunState = "failed"
	Cancelled     RunState = "cancelled"
	Interrupted   RunState = "interrupted"
	ResultUnknown RunState = "result_unknown"
	Deferred      RunState = "deferred"
)

// UnmarshalJSONFrom reads one of the states.
func (s *RunState) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	return variant(dec, s, Running, Succeeded, Failed, Cancelled, Interrupted, ResultUnknown, Deferred)
}

// Completion is how a member said its work ended.
type Completion string

const (
	Done           Completion = "done"
	Asking         Completion = "asking"
	Blocked        Completion = "blocked"
	AwaitingChecks Completion = "awaiting_checks"
)

// UnmarshalJSONFrom reads one of the completions.
func (c *Completion) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	return variant(dec, c, Done, Asking, Blocked, AwaitingChecks)
}

// RunResult is the subject a completed run worked on.
type RunResult struct {
	SubjectType string     `json:"subject_type"`
	SubjectID   string     `json:"subject_id"`
	SubjectURL  string     `json:"subject_url"`
	Status      Completion `json:"status"`
	WaitingFor  []string   `json:"waiting_for"`
}

// UnmarshalJSONFrom reads a result, refusing unknown members.
func (r *RunResult) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	type plain RunResult
	return decodeRecord(dec, (*plain)(r), true, "subject_type", "subject_id", "status")
}

// WorkIdentity is the work a run does, as its starter names it: nil is
// none, written null.
type WorkIdentity map[string]string

// same is == of two identities, none differing from an empty one.
func (w WorkIdentity) same(o WorkIdentity) bool {
	return (w == nil) == (o == nil) && maps.Equal(w, o)
}

// MarshalJSONTo writes null for none.
func (w WorkIdentity) MarshalJSONTo(enc *jsontext.Encoder) error {
	if w == nil {
		return enc.WriteToken(jsontext.Null)
	}
	return json.MarshalEncode(enc, map[string]string(w))
}

// RunRecord is the shared record of one task run. A nil FinishedAt or
// Result is not there yet.
type RunRecord struct {
	SchemaVersion    uint64            `json:"schema_version"`
	RunID            string            `json:"run_id"`
	WorkKind         string            `json:"work_kind"`
	WorkIdentity     WorkIdentity      `json:"work_identity"`
	ExecutionMode    ExecutionMode     `json:"execution_mode"`
	MemberID         string            `json:"member_id"`
	DeviceID         string            `json:"device_id"`
	Source           string            `json:"source"`
	Attributes       map[string]string `json:"attributes"`
	StartedAt        string            `json:"started_at"`
	FinishedAt       *string           `json:"finished_at"`
	Status           RunState          `json:"status"`
	SafeSummary      string            `json:"safe_summary"`
	Result           *RunResult        `json:"result"`
	ProviderEvidence []any             `json:"provider_evidence"`
}

const runnerFromPreviousAttempt = "runner_from_previous_attempt"

// ParseRunRecord reads a record, refusing unknown members; the ones it
// lacks take their defaults.
func ParseRunRecord(data []byte) (RunRecord, error) {
	record := RunRecord{SchemaVersion: base.SharedRecordSchemaVersion, Status: Running}
	err := decodeRecord(jsontext.NewDecoder(bytes.NewReader(data)), &record, true,
		"run_id", "work_kind", "execution_mode", "member_id", "device_id", "started_at")
	if record.Attributes == nil {
		record.Attributes = map[string]string{}
	}
	return record, err
}

// runner is the last recorded place of an ended run. While a retry waits
// for placement, that place still belongs to the earlier attempt.
func (r RunRecord) runner() string {
	if _, ok := r.Attributes[runnerFromPreviousAttempt]; r.Status == Running && ok {
		return ""
	}
	return r.Attributes["runner"]
}

// LeftWorkUndone tells a run that ended without finishing its work.
func (r RunRecord) LeftWorkUndone() bool {
	switch r.Status {
	case Failed, Cancelled, Interrupted, Deferred:
		return r.Result == nil
	}
	return false
}

// RunStore is a workspace's task-run records.
type RunStore struct {
	root   string
	events ActivityEvents
	index  runIndex
}

// ResumedEvent is the fact that a run which left work undone started again
// under the same record: its `started_at` stays the first start, so the
// time it stood still between `stopped_at` and this fact is known only from
// here.
const ResumedEvent = "workflow.resumed"

// RunFinish is how a run ended.
type RunFinish struct {
	Usage      *TokenUsage
	Resources  *sampling.Resources
	State      RunState
	Summary    string
	Attributes map[string]string
	Now        string
}

// RunCompletion is the completion a member recorded.
type RunCompletion struct {
	Result   RunResult
	MemberID string
	Summary  string
	Now      string
}

// RecordRunner records where run id runs.
func (s RunStore) RecordRunner(writer *base.Writer, id, runner string, lostCheckout bool) error {
	path, err := s.path(id)
	if err != nil {
		return err
	}
	if err := writer.Check(path); err != nil {
		return err
	}
	record, err := s.Read(id)
	if err != nil || record == nil {
		return err
	}
	before := keysOf(*record)
	record.Attributes["runner"] = runner
	delete(record.Attributes, runnerFromPreviousAttempt)
	if lostCheckout {
		record.Attributes["runner_lost_checkout"] = "true"
	}
	_, err = s.save(writer, &before, *record)
	return err
}

// InterruptRunning ends the runs still running at their last known fact.
// Called only while the server owns an idle workspace, before admission.
func (s RunStore) InterruptRunning(writer *base.Writer, events ActivityEvents) error {
	readable, err := s.readable(question{kind: runningQuestion}, writer)
	if err != nil {
		return err
	}
	var running []RunRecord
	for _, r := range readable {
		if r.Status == Running {
			running = append(running, r)
		}
	}
	if len(running) == 0 {
		return nil
	}
	latest, err := events.latestByTrace()
	if err != nil {
		return err
	}
	for _, record := range running {
		last, ok := parseRFC3339(record.StartedAt)
		if !ok {
			continue
		}
		later := func(stamp time.Time) {
			if !stamp.Before(last) {
				last = stamp
			}
		}
		if stamp, ok := latest[record.RunID]; ok {
			later(stamp)
		}
		for _, evidence := range record.ProviderEvidence {
			if stamp, ok := timestamp(evidence, "recorded_at"); ok {
				later(stamp)
			}
		}
		finish := RunFinish{State: Interrupted, Summary: record.SafeSummary, Now: base.FormatRFC3339(last)}
		if _, err := s.Finish(writer, record.RunID, finish, Redactor{}); err != nil {
			return err
		}
	}
	return nil
}

// DiscardIndex forgets this device's index of the workspace's records,
// after they were changed without the store (a rewrite of their URLs),
// under the workspace's lock writer holds.
func (s RunStore) DiscardIndex(writer *base.Writer) error {
	return s.index.discard(writer)
}

// OpenRunStore is the workspace's task-run records.
func OpenRunStore(workspace string) RunStore {
	return RunStore{
		root:   filepath.Join(workspace, ".guildbotics/state/task-runs"),
		events: OpenActivityEvents(workspace),
		index:  openRunIndex(workspace),
	}
}

func (s RunStore) path(runID string) (string, error) {
	id := strings.TrimSpace(runID)
	if err := checkedID(id); err != nil {
		return "", err
	}
	return filepath.Join(s.root, id, "result.json"), nil
}

// Read is the record of run runID, nil when there is none.
func (s RunStore) Read(runID string) (*RunRecord, error) {
	path, err := s.path(runID)
	if err != nil {
		return nil, err
	}
	data, present, err := s.index.area().ReadIfPresent(path)
	if err != nil || !present {
		return nil, err
	}
	record, err := ParseRunRecord(data)
	if err != nil {
		return nil, err
	}
	return &record, nil
}

// save writes record, whose keys were before (nil for a new record). The
// index learns of a change of keys around the write.
func (s RunStore) save(writer *base.Writer, before *runKeys, record RunRecord) (RunRecord, error) {
	record.SchemaVersion = base.SharedRecordSchemaVersion
	path, err := s.path(record.RunID)
	if err != nil {
		return RunRecord{}, err
	}
	keys := keysOf(record)
	write := func() error { return writer.WriteJSON(path, record) }
	if before != nil && before.equal(keys) {
		err = write()
	} else {
		// Keyed by its directory's name, as a rebuild names it.
		err = s.index.save(strings.TrimSpace(record.RunID), keys, write)
	}
	return record, err
}

// Start records that incoming started: reads and writes go through the same
// held capability. The caller supplies the run's trace identity, device
// identity, and clock, rather than globals.
func (s RunStore) Start(writer *base.Writer, incoming RunRecord, redactor Redactor) (RunRecord, error) {
	path, err := s.path(incoming.RunID)
	if err != nil {
		return RunRecord{}, err
	}
	if err := writer.Check(path); err != nil {
		return RunRecord{}, err
	}
	current, err := s.Read(incoming.RunID)
	if err != nil {
		return RunRecord{}, err
	}
	if current == nil {
		attributes := incoming.Attributes
		incoming.Attributes = map[string]string{}
		firstSeen(incoming.Attributes, attributes, redactor)
		return s.save(writer, nil, incoming)
	}
	record := *current
	before := keysOf(record)
	if record.FinishedAt != nil && !record.LeftWorkUndone() {
		return s.save(writer, &before, record)
	}
	if record.FinishedAt != nil {
		fact := map[string]any{"type": ResumedEvent, "trace_id": record.RunID,
			"person_id": incoming.MemberID, "timestamp": incoming.StartedAt,
			"payload": map[string]any{"stopped_at": *record.FinishedAt, "stopped_status": string(record.Status)}}
		if _, err := s.events.Record(writer, fact, redactor); err != nil {
			return RunRecord{}, err
		}
		if _, ok := record.Attributes["runner"]; ok {
			record.Attributes[runnerFromPreviousAttempt] = "true"
			delete(record.Attributes, "resources")
		}
	}
	record.WorkKind = incoming.WorkKind
	record.ExecutionMode = incoming.ExecutionMode
	record.MemberID = incoming.MemberID
	record.DeviceID = incoming.DeviceID
	record.WorkIdentity = incoming.WorkIdentity
	if incoming.Source != "" {
		record.Source = incoming.Source
	}
	firstSeen(record.Attributes, incoming.Attributes, redactor)
	record.Status = Running
	record.FinishedAt = nil
	return s.save(writer, &before, record)
}

// Append records item, evidence or a progress message, of the run seed
// starts when it has not started yet.
func (s RunStore) Append(writer *base.Writer, seed RunRecord, item any, now string, redactor Redactor) (RunRecord, error) {
	path, err := s.path(seed.RunID)
	if err != nil {
		return RunRecord{}, err
	}
	if err := writer.Check(path); err != nil {
		return RunRecord{}, err
	}
	attributes := seed.Attributes
	seed.Attributes = map[string]string{}
	firstSeen(seed.Attributes, attributes, redactor)
	current, err := s.Read(seed.RunID)
	if err != nil {
		return RunRecord{}, err
	}
	record := seed
	var before *runKeys
	if current != nil {
		keys := keysOf(*current)
		record, before = *current, &keys
	}
	for _, key := range []string{"work_kind", "member_id", "device_id"} {
		if value := asText(get(item, key)); value != "" {
			switch key {
			case "work_kind":
				record.WorkKind = value
			case "member_id":
				record.MemberID = value
			default:
				record.DeviceID = value
			}
		}
	}
	if mode, ok := get(item, "execution_mode").(string); ok && slices.Contains([]ExecutionMode{Autonomous, UserInitiated, Remote}, ExecutionMode(mode)) {
		record.ExecutionMode = ExecutionMode(mode)
	}
	if eqStr(get(item, "kind"), "evidence") {
		if kind := asText(get(item, "evidence_type")); kind != "" {
			payload, ok := lookup(item, "payload")
			if !ok {
				payload = map[string]any{}
			}
			record.ProviderEvidence = append(append([]any(nil), record.ProviderEvidence...),
				map[string]any{"recorded_at": now, "type": kind, "payload": redactor.Redact(clone(payload))})
		}
	} else if message := asText(get(item, "message")); message != "" {
		record.SafeSummary = redactor.Text(message)
	}
	// Stamp after the incoming mapping, including a foreign generation.
	return s.save(writer, before, record)
}

// Finish ends run id; nil when it never started.
func (s RunStore) Finish(writer *base.Writer, id string, finish RunFinish, redactor Redactor) (*RunRecord, error) {
	if finish.State == Running {
		return nil, errors.New("invalid terminal state")
	}
	path, err := s.path(id)
	if err != nil {
		return nil, err
	}
	if err := writer.Check(path); err != nil {
		return nil, err
	}
	current, err := s.Read(id)
	if err != nil || current == nil {
		return nil, err
	}
	record := *current
	before := keysOf(record)
	firstSeen(record.Attributes, finish.Attributes, redactor)
	// Keep the strict shared record readable by earlier builds. Attributes
	// carry strings, including the JSON object for this execution.
	if res := finish.Resources; res != nil && res.CPUs != 0 {
		data, err := json.Marshal(res)
		if err != nil {
			return nil, err
		}
		record.Attributes["resources"] = string(data)
		record.Attributes["runner"] = res.Runner
		delete(record.Attributes, runnerFromPreviousAttempt)
	}
	if record.FinishedAt == nil {
		finish.Usage.save(record.Attributes)
		now := finish.Now
		record.FinishedAt = &now
		record.Status = finish.State
		record.SafeSummary = redactor.Text(finish.Summary)
	}
	saved, err := s.save(writer, &before, record)
	if err != nil {
		return nil, err
	}
	return &saved, nil
}

// RecordCompletion persists a completion after the host's capability has
// checked its evidence and PR readiness, using the same held transaction.
func (s RunStore) RecordCompletion(writer *base.Writer, id string, completion RunCompletion, redactor Redactor) (RunRecord, error) {
	path, err := s.path(id)
	if err != nil {
		return RunRecord{}, err
	}
	if err := writer.Check(path); err != nil {
		return RunRecord{}, err
	}
	current, err := s.Read(id)
	if err != nil {
		return RunRecord{}, err
	}
	if current == nil {
		return RunRecord{}, errors.New("task run has not started")
	}
	record := *current
	before := keysOf(record)
	switch completion.Result.Status {
	case Done, AwaitingChecks:
		record.Status = Succeeded
	case Asking, Blocked:
		record.Status = Failed
	}
	if record.WorkKind == "member-work" {
		record.WorkKind = completion.Result.SubjectType
	}
	result := completion.Result
	record.Result = &result
	record.MemberID = completion.MemberID
	record.SafeSummary = redactor.Text(completion.Summary)
	now := completion.Now
	record.FinishedAt = &now
	return s.save(writer, &before, record)
}

// saved is the record in dir, an entry of the task runs; false when it holds
// none, as a file the OS left there does not.
func (s RunStore) saved(dir string) ([]byte, bool, error) {
	if mode, err := s.index.area().Mode(dir); err == nil && mode.IsRegular() {
		return nil, false, nil
	}
	return s.index.area().ReadIfPresent(filepath.Join(dir, "result.json"))
}

// Records is every record, strictly, for workflow decisions: a malformed
// record must never become an apparent absence of completed work.
func (s RunStore) Records() ([]RunRecord, error) {
	dirs, err := children(s.index.area(), s.root)
	if err != nil {
		return nil, err
	}
	var records []RunRecord
	for _, dir := range dirs {
		data, present, err := s.saved(dir)
		if err != nil {
			return nil, err
		}
		if !present {
			continue
		}
		record, err := ParseRunRecord(data)
		if err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	return records, nil
}

// RecordsOf is the member's runs of the work, as strictly as Records: only
// the records the index cannot set aside are opened, and a malformed one
// among them fails the read. Read under the workspace's lock writer holds,
// to decide what to save.
func (s RunStore) RecordsOf(writer *base.Writer, member string, work WorkIdentity) ([]RunRecord, error) {
	return s.strict(question{kind: workQuestion, member: member, identity: work}, writer, func(r RunRecord) bool {
		return r.MemberID == member && r.WorkIdentity.same(work)
	})
}

// MemberRecords is the member's runs, as strictly as Records. Patrol
// decides a member's work from them.
func (s RunStore) MemberRecords(member string) ([]RunRecord, error) {
	return s.strict(question{kind: memberQuestion, member: member}, nil, func(r RunRecord) bool {
		return r.MemberID == member
	})
}

// CLILimit is one failed attempt. A retried chat keeps its run ID.
type CLILimit struct {
	RunID, Tool, Model, At, RetryAt string
	index                           int
}

func (r RunRecord) pendingLimits() []CLILimit {
	var stops []CLILimit
	for i, item := range r.ProviderEvidence {
		if !eqStr(get(item, "type"), "cli_rate_limited") {
			continue
		}
		p := get(item, "payload")
		tool := asText(get(p, "tool"))
		if tool != "" && asText(get(p, "cleared_at")) == "" {
			stops = append(stops, CLILimit{RunID: r.RunID, index: i,
				Tool: tool, Model: asText(get(p, "model")),
				At: asText(get(item, "recorded_at")), RetryAt: asText(get(p, "retry_after_at"))})
		}
	}
	return stops
}

// PendingLimits reads the CLI stops that have no recovery on record.
func (s RunStore) PendingLimits(writer *base.Writer) ([]CLILimit, error) {
	runs, err := s.readable(question{kind: limitedQuestion}, writer)
	if err != nil {
		return nil, err
	}
	var stops []CLILimit
	for _, r := range runs {
		stops = append(stops, r.pendingLimits()...)
	}
	return stops, nil
}

// ClearLimit marks a stop read under the same shared write lock.
func (s RunStore) ClearLimit(writer *base.Writer, stop CLILimit, at time.Time) error {
	r, err := s.Read(stop.RunID)
	if err != nil || r == nil {
		return err
	}
	before := keysOf(*r)
	payload := get(r.ProviderEvidence[stop.index], "payload").(map[string]any)
	payload["cleared_at"] = base.FormatRFC3339(at)
	_, err = s.save(writer, &before, *r)
	return err
}

func (s RunStore) strict(q question, writer *base.Writer, keep func(RunRecord) bool) ([]RunRecord, error) {
	ids, err := s.index.candidates(q, writer)
	if err != nil {
		return nil, err
	}
	var records []RunRecord
	for _, id := range ids {
		data, present, err := s.saved(filepath.Join(s.root, id))
		if err != nil {
			return nil, err
		}
		if !present {
			continue
		}
		record, err := ParseRunRecord(data)
		if err != nil {
			return nil, err
		}
		if keep(record) {
			records = append(records, record)
		}
	}
	return records, nil
}

// RecordsBetween is the runs overlapping the window. Timeline reads skip
// corrupt records, like the Python screen reader.
func (s RunStore) RecordsBetween(start, end time.Time) ([]RunRecord, error) {
	readable, err := s.readable(question{kind: betweenQuestion, start: start, end: end}, nil)
	if err != nil {
		return nil, err
	}
	var matched []RunRecord
	for _, record := range readable {
		started, ok := parseRFC3339(record.StartedAt)
		finished, ended := time.Time{}, false
		if record.FinishedAt != nil {
			finished, ended = parseRFC3339(*record.FinishedAt)
		}
		if ok && !started.After(end) && (!ended || !finished.Before(start)) {
			matched = append(matched, record)
		}
	}
	return matched, nil
}

// readable is the readable records the index cannot set aside for q.
func (s RunStore) readable(q question, writer *base.Writer) ([]RunRecord, error) {
	ids, err := s.index.candidates(q, writer)
	if err != nil {
		return nil, err
	}
	var records []RunRecord
	for _, id := range ids {
		if record, ok := s.readableRecord(filepath.Join(s.root, id)); ok {
			records = append(records, record)
		}
	}
	return records, nil
}

func (s RunStore) readableRecord(dir string) (RunRecord, bool) {
	data, ok := readable(s.index.area(), filepath.Join(dir, "result.json"))
	if !ok {
		return RunRecord{}, false
	}
	record, err := ParseRunRecord(data)
	ok = err == nil && checkedID(record.RunID) == nil && strings.TrimSpace(record.RunID) == record.RunID &&
		filepath.Base(dir) == record.RunID
	return record, ok
}

// SummariesBySubject is the latest summary of each subject and member's
// completed runs.
func (s RunStore) SummariesBySubject() (map[[2]string]string, error) {
	type latest struct{ finished, summary string }
	found := map[[2]string]latest{}
	for _, dir := range readableChildren(s.index.area(), s.root) {
		record, ok := s.readableRecord(dir)
		if !ok || record.FinishedAt == nil || record.Result == nil {
			continue
		}
		summary := strings.TrimSpace(record.SafeSummary)
		if record.Result.SubjectID == "" || summary == "" {
			continue
		}
		key := [2]string{record.Result.SubjectID, record.MemberID}
		if *record.FinishedAt >= found[key].finished {
			found[key] = latest{*record.FinishedAt, summary}
		}
	}
	summaries := make(map[[2]string]string, len(found))
	for key, value := range found {
		summaries[key] = value.summary
	}
	return summaries, nil
}

// firstSeen adds incoming's nonempty shared attributes current lacks.
func firstSeen(current, incoming map[string]string, redactor Redactor) {
	for key, value := range incoming {
		if value == "" || slices.Contains(localOnly, key) {
			continue
		}
		if _, ok := current[key]; !ok {
			current[key] = redactor.Text(value)
		}
	}
}

func checkedID(id string) error {
	if id == "" || id == "." || id == ".." || strings.ContainsAny(id, "/\\") {
		return errors.New("invalid record identifier")
	}
	return nil
}

// TokenUsage totals CLI turn summaries across a run. Only these numeric
// counts may cross the boundary into shared attributes.
type TokenUsage struct {
	mu     sync.Mutex
	totals map[string]int64
}

func (u *TokenUsage) Add(usage map[string]any) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.totals == nil {
		u.totals = make(map[string]int64)
	}
	for _, key := range []string{"input_tokens", "cached_input_tokens", "cache_creation_input_tokens", "output_tokens"} {
		if n, ok := usage[key].(float64); ok && n >= 0 && n <= 1<<53 && float64(int64(n)) == n {
			u.totals["usage."+key] += int64(n)
		}
	}
}

func (u *TokenUsage) save(attributes map[string]string) {
	if u == nil {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	for key, n := range u.totals {
		previous, _ := strconv.ParseInt(attributes[key], 10, 64)
		attributes[key] = strconv.FormatInt(previous+n, 10)
	}
}
