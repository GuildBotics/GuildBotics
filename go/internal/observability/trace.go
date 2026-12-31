package observability

// Traces: one bounded unit of work each (one manual command run, one
// scheduled run, one received event), as the Python version's
// `guildbotics/utils/correlation.py` has them. A run is its trace
// (`run_id == trace_id`): whatever starts a run takes the Trace it runs in,
// so there is no way to start one outside a trace.

import (
	"context"
	"errors"
	"reflect"
	"time"
)

// Announce is told of each event a trace records, as it is recorded.
type Announce func(record map[string]any)

// Trace is one bounded unit of work, and where its records go. Its builder
// methods return a changed copy.
type Trace struct {
	diagnostics Diagnostics
	announce    Announce
	id          string
	source      string
	personID    string
	workflow    string
	command     string
	attributes  map[string]any
	span        *SpanContext
}

// Failure is how a run that did not succeed ended, as its `command.failed`
// names it: ErrorType names what failed, as the screens name it (the Python
// version's exception type name). A failure may also implement FailureCode,
// FailureMessage and FailureDeferral.
type Failure interface {
	error
	ErrorType() string
}

// FailureCode is what the screens do about a failure: empty for a plain one,
// or one the alert rules know, such as `cli_agent_authentication`.
type FailureCode interface{ Code() string }

// FailureMessage is why it failed, when the record says more than its type
// and code.
type FailureMessage interface{ FailureMessage() (string, bool) }

// FailureDiagnosticMessage replaces the message only in local diagnostics.
type FailureDiagnosticMessage interface{ FailureDiagnosticMessage() string }

// FailureDeferral tells a failure that only deferred the run.
type FailureDeferral interface{ Deferred(source string) bool }

// ResumeTrace reopens the boundary of a persisted retry, retaining its run
// identity.
func ResumeTrace(diagnostics Diagnostics, source, id string) (Trace, error) {
	if err := checkedID(id); err != nil {
		return Trace{}, err
	}
	// Built here rather than through OpenTrace, as Rust's `Self::open`, so
	// that the boundary scan does not read it as a root.
	return Trace{diagnostics: diagnostics, id: id, source: source, attributes: map[string]any{}}, nil
}

// OpenTrace opens a new trace from source (`manual`, `scheduled`, ...).
func OpenTrace(diagnostics Diagnostics, source string) Trace {
	return Trace{diagnostics: diagnostics, id: newID(), source: source, attributes: map[string]any{}}
}

// Announced tells announce of every event this trace records from now on.
func (t Trace) Announced(announce Announce) Trace {
	t.announce = announce
	return t
}

// Person names the member the trace runs for.
func (t Trace) Person(personID string) Trace {
	t.personID = personID
	return t
}

// Workflow names the workflow the trace runs.
func (t Trace) Workflow(workflow string) Trace {
	t.workflow = workflow
	return t
}

// Command identifies the command on domain events outside its execution.
func (t Trace) Command(command string) Trace {
	t.command = command
	return t
}

// Correlation is the correlation of a domain event written to the shared
// activity store.
func (t Trace) Correlation() map[string]any {
	return map[string]any{"trace_id": t.id, "source": t.source, "person_id": t.personID,
		"command": t.command, "workflow": t.workflow, "attributes": cloneObject(t.attributes)}
}

func (t Trace) spanFields() (spanID, parentID, callID any, name string) {
	if t.span == nil {
		return nil, nil, nil, ""
	}
	spanID, callID = t.span.ID, t.span.CallID
	if t.span.ParentID != nil {
		parentID = *t.span.ParentID
	}
	return spanID, parentID, callID, t.span.Name
}

// EventFields is the correlation an event of the server's event bus
// carries: the trace's, and its span's without the call id.
func (t Trace) EventFields() map[string]any {
	spanID, parentID, _, name := t.spanFields()
	return map[string]any{"trace_id": t.id, "span_id": spanID, "parent_id": parentID, "span": name,
		"source": t.source, "person_id": t.personID, "command": t.command, "workflow": t.workflow,
		"attributes": cloneObject(t.attributes)}
}

// Attribute adds an attribute every record of the trace carries; a null
// adds none.
func (t Trace) Attribute(key string, value any) Trace {
	if value != nil {
		t.attributes = cloneObject(t.attributes)
		t.attributes[key] = value
	}
	return t
}

// ID is the trace's id, which is also the id of the run it covers.
func (t Trace) ID() string {
	return t.id
}

func (t Trace) recordValue(eventType, personID, command string, payload map[string]any) map[string]any {
	kind := "event"
	if eventType == "command.output" {
		kind = "io"
	}
	if personID == "" {
		// The member the run names, else the trace's, as in the Python version.
		personID = t.personID
	}
	if command == "" {
		command = t.command
	}
	spanID, parentID, callID, name := t.spanFields()
	if payload == nil {
		payload = map[string]any{}
	}
	return map[string]any{"kind": kind, "type": eventType, "trace_id": t.id, "span_id": spanID,
		"parent_id": parentID, "call_id": callID, "span": name, "source": t.source,
		"person_id": personID, "command": command, "workflow": t.workflow,
		"attributes": cloneObject(t.attributes), "payload": payload,
		"timestamp": rfc3339Micros(time.Now(), false)}
}

func (t Trace) record(eventType, personID, command string, payload map[string]any) {
	t.write(t.recordValue(eventType, personID, command, payload), "")
}

func (t Trace) write(record map[string]any, diagnosticMessage string) {
	local := record
	if diagnosticMessage != "" {
		local = cloneObject(record)
		local["payload"].(map[string]any)["message"] = diagnosticMessage
	}
	t.diagnostics.Record(local)
	if t.announce != nil && record["kind"] == "event" {
		t.announce(record)
	}
}

// EventOnce appends a domain event only when this trace transcript does not
// already contain its type. Read/write failures prevent the caller from
// acknowledging recoverable work.
func (t Trace) EventOnce(eventType string, payload map[string]any) (bool, error) {
	return t.diagnostics.RecordOnce(t.recordValue(eventType, "", "", payload))
}

// JoinTrace joins an existing execution without opening or ending a
// boundary.
func JoinTrace(diagnostics Diagnostics, id string) JoinedTrace {
	return JoinedTrace{Trace{diagnostics: diagnostics, id: id, attributes: map[string]any{}}}
}

// Span is a nested operation with its own span and call ids, but the same
// trace.
func (t Trace) Span(name string) JoinedTrace {
	span := &SpanContext{ID: newID(), CallID: newID(), Name: name}
	if t.span != nil {
		parent := t.span.ID
		span.ParentID = &parent
	}
	t.span = span
	return JoinedTrace{t}
}

// Event writes an event with this execution's correlation fields.
func (t Trace) Event(eventType string, payload map[string]any) {
	t.record(eventType, "", "", payload)
}

// DiagnosticTerminal records the outcome of a diagnostic scenario once it
// returns, including when the request is cancelled before a result exists.
func (t Trace) DiagnosticTerminal(ctx context.Context, result *map[string]any, cancelledMessage string) func() {
	return func() {
		if ctx.Err() != nil {
			t.Event("command.failed", map[string]any{"command": "diagnostics", "error_type": "CancelledError",
				"code": "cancelled", "message": cancelledMessage})
			return
		}
		if *result == nil {
			t.Event("command.failed", map[string]any{"command": "diagnostics", "error_type": "panic"})
			return
		}
		t.Event("diagnostics.completed", *result)
	}
}

// ReviewLimit records the terminal fact even when conversion is interrupted.
func (t Trace) ReviewLimit(payload map[string]any, convert func()) {
	t.Event("review_limit.started", payload)
	defer t.Event("review_limit.finished", payload)
	convert()
}

// RunCommand runs run, the command `command` of the member personID, between
// the records that say it started and how it ended. Only the layer that
// opens a trace can say that the whole execution ended, and it says so
// however it ends: a run cancelled through ctx before it ends, such as by a
// stop, is recorded as cancelled, and one that panics as a panic, so its
// trace never reads as still running.
func RunCommand[T any](ctx context.Context, t Trace, command, personID string, run func(context.Context) (T, error)) (result T, err error) {
	payload := func() map[string]any { return map[string]any{"command": command, "person": personID} }
	t.record("command.started", personID, command, payload())
	ended := false
	defer func() {
		if ended {
			return
		}
		// A goroutine that exits without returning was stopped, as a
		// dropped future is cancelled.
		failed := payload()
		failed["error_type"], failed["code"] = "CancelledError", "cancelled"
		defect := recover()
		if defect != nil {
			failed["error_type"], failed["code"] = "panic", ""
		}
		t.record("command.failed", personID, command, failed)
		if defect != nil {
			panic(defect)
		}
	}()
	result, err = run(ctx)
	ended = true
	if err == nil {
		t.record("command.finished", personID, command, payload())
		return result, nil
	}
	failed := payload()
	event := "command.failed"
	diagnosticMessage := ""
	if cause := ctx.Err(); cause != nil && errors.Is(err, cause) {
		failed["error_type"], failed["code"] = "CancelledError", "cancelled"
	} else {
		failed["error_type"], failed["code"] = ErrorType(err), ""
		if coded, ok := err.(FailureCode); ok {
			failed["code"] = coded.Code()
		}
		if messaged, ok := err.(FailureMessage); ok {
			if message, ok := messaged.FailureMessage(); ok {
				failed["message"] = message
			}
		}
		if deferral, ok := err.(FailureDeferral); ok && deferral.Deferred(t.source) {
			event = "command.deferred"
		}
		if detail, ok := err.(FailureDiagnosticMessage); ok {
			diagnosticMessage = detail.FailureDiagnosticMessage()
		}
	}
	t.write(t.recordValue(event, personID, command, failed), diagnosticMessage)
	return result, err
}

// ErrorType is the failure's own name for what failed, else the name of the
// error's type.
func ErrorType(err error) string {
	if failure, ok := err.(Failure); ok {
		return failure.ErrorType()
	}
	kind := reflect.TypeOf(err)
	for kind.Kind() == reflect.Pointer {
		kind = kind.Elem()
	}
	return kind.Name()
}

// CommandOutput records the nonempty text returned by a command, before its
// boundary ends.
func (t Trace) CommandOutput(command, personID, output string) {
	if output != "" {
		t.record("command.output", personID, command, map[string]any{"output": output})
	}
}

// SpanContext is the span a record of a nested operation names.
type SpanContext struct {
	ID       string
	CallID   string
	ParentID *string
	Name     string
}

// JoinedTrace is a participant: it can record operations, but cannot run an
// owner's boundary. Correlation is explicit, so it cannot leak to another
// concurrent task.
type JoinedTrace struct {
	trace Trace
}

// Command names the command of the operations recorded.
func (j JoinedTrace) Command(command string) JoinedTrace {
	j.trace.command = command
	return j
}

// Person names the member of the operations recorded.
func (j JoinedTrace) Person(personID string) JoinedTrace {
	j.trace.personID = personID
	return j
}

// Attribute adds an attribute every record carries.
func (j JoinedTrace) Attribute(key string, value any) JoinedTrace {
	j.trace = j.trace.Attribute(key, value)
	return j
}

// Span is a nested operation.
func (j JoinedTrace) Span(name string) JoinedTrace {
	return j.trace.Span(name)
}

// Event writes an event with this execution's correlation fields.
func (j JoinedTrace) Event(eventType string, payload map[string]any) {
	j.trace.Event(eventType, payload)
}
