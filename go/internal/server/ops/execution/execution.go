// Package execution owns admission, work exclusion, and run settlement.
package execution

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"sync"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/sampling"
	"guildbotics/go/internal/observability"
)

var (
	ErrPaused     = errors.New("work is paused")
	ErrDraining   = errors.New("execution is draining")
	ErrDuplicate  = errors.New("work already admitted")
	ErrUnfinished = errors.New("prior run has not settled")
)

type Boundary struct {
	Instructions Instructions
	force        context.Context
	cancel       context.CancelFunc
	mu           sync.Mutex
	handoffs     map[string][][2]string
	active       map[string]Active
	work         map[WorkKey]string
	pending      map[string]bool
	draining     bool
	idle         chan struct{}
}

type Active struct {
	ID        string         `json:"id"`
	Source    string         `json:"source"`
	Person    string         `json:"person_id"`
	Command   string         `json:"command"`
	Started   string         `json:"started_at"`
	Target    map[string]any `json:"target"`
	Paused    bool           `json:"paused,omitzero"`
	Stoppable bool           `json:"stoppable,omitzero"`
	Waiting   bool           `json:"waiting_for_capacity"`
}

// WorkKey names an item within a workspace. Chat threads are shared by members.
type WorkKey [5]string

func Item(workspace, person, kind, subject string) WorkKey {
	return WorkKey{"item", workspace, person, kind, subject}
}

func Thread(workspace, service, channel, thread string) WorkKey {
	return WorkKey{"chat", workspace, service, channel, thread}
}

// Reservation is work a run holds until it ends. A pause of the work refuses
// the run unless IgnorePause is set.
type Reservation struct {
	Key         WorkKey
	IgnorePause bool
}

type WorkBusy struct{ Active }

func (e *WorkBusy) Error() string { return "work is already running" }

func (b *Boundary) HasWork(key WorkKey) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, busy := b.work[key]
	return busy
}

func (b *Boundary) ThreadBusy(key WorkKey) (bool, error) {
	paused, err := b.Instructions.Paused(key)
	return paused || b.HasWork(key), err
}

func (b *Boundary) Waiting(person string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, run := range b.active {
		if run.Person == person && run.Waiting {
			return true
		}
	}
	return false
}

func (b *Boundary) SetWaiting(id string, waiting bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if run, ok := b.active[id]; ok {
		run.Waiting = waiting
		b.active[id] = run
	}
}

func (b *Boundary) Active() []Active {
	b.mu.Lock()
	defer b.mu.Unlock()
	rows := make([]Active, 0, len(b.active))
	for _, row := range b.active {
		rows = append(rows, row)
	}
	slices.SortFunc(rows, func(a, b Active) int {
		if a.ID < b.ID {
			return -1
		}
		if a.ID > b.ID {
			return 1
		}
		return 0
	})
	return rows
}

func (b *Boundary) Busy() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.active) > 0
}

func (b *Boundary) Drain() <-chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.draining {
		b.draining = true
		b.idle = make(chan struct{})
		if len(b.active) == 0 {
			close(b.idle)
		}
	}
	return b.idle
}

// Drained returns the current drain's completion channel, if admissions are closed.
func (b *Boundary) Drained() <-chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.draining {
		return nil
	}
	return b.idle
}

func (b *Boundary) Cancel() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cancel != nil {
		b.cancel()
	}
}

func (b *Boundary) Reopen(drained <-chan struct{}) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.idle == drained && len(b.active) == 0 {
		b.draining = false
		b.force, b.cancel = nil, nil
	}
}

func (b *Boundary) Members(people []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pending = make(map[string]bool, len(people))
	for _, person := range people {
		b.pending[person] = false
	}
}

func (b *Boundary) Wake(except string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for person := range b.pending {
		if person != except {
			b.pending[person] = true
		}
	}
}

func (b *Boundary) TakeWake(person string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	pending, known := b.pending[person]
	if known {
		b.pending[person] = false
	}
	return pending
}

type Admission struct {
	CLI                          *CLIResult
	Usage                        *observability.TokenUsage
	Resources                    *sampling.Resources
	Workspace, Identity, Command string
	Record                       observability.RunRecord
	Redactor                     observability.Redactor
	Key                          WorkKey
	Additional                   []Reservation
	Now                          func() time.Time
	Log                          *slog.Logger
}

// Run holds the work keys through settlement, including after cancellation
// or a panic. Only the journal write of a manual run is best effort.
func (b *Boundary) Run(ctx context.Context, a Admission, run func(context.Context) observability.RunState) (err error) {
	// Lock in the same order as NextInstruction. A pause after selection
	// either prevents admission or reaches the newly claimed run.
	// Scheduled commands have no item claim. Use the configured command line
	// for pause checks without reserving unrelated scheduled slots.
	controlKey := a.Key
	if controlKey == (WorkKey{}) && a.Record.Source != "manual" {
		controlKey = Item(a.Workspace, a.Record.MemberID, "command", a.Redactor.Text(a.Record.WorkKind))
	}
	if controlKey != (WorkKey{}) {
		q := &b.Instructions
		q.mu.Lock()
		if err := q.load(a.Workspace); err != nil {
			q.mu.Unlock()
			return err
		}
		for _, work := range append([]Reservation{{Key: controlKey}}, a.Additional...) {
			if !work.IgnorePause && q.control[work.Key].Action == "pause" {
				q.mu.Unlock()
				return ErrPaused
			}
		}
		b.mu.Lock()
		q.mu.Unlock()
	} else {
		b.mu.Lock()
	}
	if b.draining {
		b.mu.Unlock()
		return ErrDraining
	}
	record := a.Record
	if b.active == nil {
		b.active = make(map[string]Active)
		if b.work == nil {
			b.work = make(map[WorkKey]string)
		}
	}
	active := Active{ID: record.RunID, Source: record.Source, Person: record.MemberID,
		Command: a.Redactor.Text(a.Command), Started: record.StartedAt, Target: target(record, a.Redactor)}
	reserved := append([]Reservation{{Key: a.Key}}, a.Additional...)
	for _, work := range reserved {
		if id, busy := b.work[work.Key]; busy {
			other := b.active[id]
			b.mu.Unlock()
			return &WorkBusy{Active: other}
		}
	}
	if _, busy := b.active[record.RunID]; busy {
		b.mu.Unlock()
		return ErrDuplicate
	}
	for _, work := range reserved {
		if work.Key != (WorkKey{}) {
			b.work[work.Key] = record.RunID
		}
	}
	b.active[record.RunID] = active
	if b.force == nil {
		b.force, b.cancel = context.WithCancel(context.Background())
	}
	force := b.force
	b.mu.Unlock()
	ctx, cancel := context.WithCancelCause(ctx)
	stop := context.AfterFunc(force, func() { cancel(context.Canceled) })
	defer stop()
	defer cancel(nil)
	if force.Err() != nil {
		cancel(context.Canceled)
	}
	defer func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		delete(b.active, a.Record.RunID)
		b.release(record.RunID)
		if b.draining && len(b.active) == 0 {
			close(b.idle)
		}
	}()
	if record.WorkIdentity == nil {
		record.WorkIdentity = observability.WorkIdentity{"work_id": record.RunID}
	}
	writes := base.NewSharedWrites(a.Identity, a.Workspace)
	store := observability.OpenRunStore(a.Workspace)
	manual := record.Source == "manual"
	err = writes.Transaction(func(writer *base.Writer) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		b.mu.Lock()
		draining := b.draining
		b.mu.Unlock()
		if draining {
			return ErrDraining
		}
		if !manual {
			prior, err := store.RecordsOf(writer, record.MemberID, record.WorkIdentity)
			if err != nil {
				return err
			}
			for _, other := range prior {
				// An unfinished admission can outlive a failed startup recovery.
				// A duplicate would acknowledge the slot before it was settled.
				if other.Status == observability.Running && other.Result == nil {
					return ErrUnfinished
				}
				if !other.LeftWorkUndone() {
					return ErrDuplicate
				}
			}
		}
		_, err := store.Start(writer, record, a.Redactor)
		return err
	})
	if err != nil {
		if !manual || errors.Is(err, ErrDraining) || ctx.Err() != nil {
			return err
		}
		a.Log.Warn("cannot record manual command admission", "error", err)
	}
	q := &b.Instructions
	if controlKey != (WorkKey{}) {
		q.mu.Lock()
		if q.running == nil {
			q.running = map[string]ownerRun{}
		}
		q.running[record.RunID] = ownerRun{controlKey, record.MemberID, cancel}
		b.mu.Lock()
		active.Stoppable = true
		b.active[record.RunID] = active
		b.mu.Unlock()
		q.mu.Unlock()
	}
	state := observability.Cancelled
	defer func() {
		panicValue := recover()
		q.mu.Lock()
		delete(q.running, record.RunID)
		q.mu.Unlock()
		if panicValue != nil {
			state = observability.Failed
		}
		summary := "Execution was cancelled or failed."
		attributes := map[string]string{}
		switch state {
		case observability.Succeeded:
			summary = "Execution completed."
		case observability.Deferred:
			summary = "Waiting for an unavailable service."
		case observability.Interrupted:
			attributes["interrupted_for"] = "server_stop"
			summary = "Interrupted for the server to stop; the next run resumes the work."
		}
		if errors.Is(context.Cause(ctx), ErrPaused) {
			state = observability.Cancelled
			attributes["cancelled_by"] = "owner"
			summary = "Stopped by the owner. Work paused."
		}
		success := state == observability.Succeeded && a.CLI != nil && a.CLI.Tool != "" && !a.CLI.Limited
		if success {
			attributes["cli.tool"], attributes["cli.model"] = a.CLI.Tool, a.CLI.Model
		}
		finish := writes.Transaction(func(writer *base.Writer) error {
			_, err := store.Finish(writer, record.RunID, observability.RunFinish{Resources: a.Resources, Usage: a.Usage,
				State: state, Summary: summary, Now: base.FormatRFC3339(a.Now()), Attributes: attributes,
			}, a.Redactor)
			if err == nil && success {
				if started, ok := base.ParseTimestamp(record.StartedAt); ok {
					return clearLimits(store, writer, a.CLI.Tool, &a.CLI.Model, started)
				}
			}
			return err
		})
		if state != observability.Deferred {
			b.Wake(record.MemberID)
		}
		if finish != nil {
			a.Log.Warn("cannot record command completion", "error", finish)
			if !manual {
				err = finish
			}
		}
		if panicValue != nil {
			panic(panicValue)
		}
	}()
	state = run(ctx)
	return nil
}

func target(record observability.RunRecord, mask observability.Redactor) map[string]any {
	if thread := record.Attributes["chat.thread"]; thread != "" {
		return map[string]any{"kind": "chat", "channel": mask.Text(record.Attributes["chat.channel"]), "thread": mask.Text(thread)}
	}
	kind := record.Attributes["target.kind"]
	url := record.WorkIdentity["ticket_url"]
	if kind == "pull_request" && record.WorkIdentity["pull_request_url"] != "" {
		url = record.WorkIdentity["pull_request_url"]
	}
	if url == "" {
		url = record.Attributes["target.url"]
	}
	if (kind != "ticket" && kind != "pull_request") || url == "" {
		return nil
	}
	row := map[string]any{"kind": kind, "url": mask.Text(url), "title": mask.Text(record.Attributes["target.title"]), "label": mask.Text(record.Attributes["target.label"])}
	if kind == "pull_request" {
		reason := record.WorkIdentity["trigger_reason"]
		row["authored"] = reason == "pull_request_feedback" || reason == "pull_request_checks"
	}
	return row
}

func Recover(identity, workspace string) error {
	return base.NewSharedWrites(identity, workspace).Transaction(func(writer *base.Writer) error {
		return observability.OpenRunStore(workspace).InterruptRunning(writer, observability.OpenActivityEvents(workspace))
	})
}

// TakeLock retries once so the previous holder can finish releasing it.
func TakeLock(ctx context.Context, path string) (*base.FileLock, error) {
	lock, err := base.TryLock(path)
	if err != nil || lock != nil {
		return lock, err
	}
	timer := time.NewTimer(10 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return base.TryLock(path)
	}
}

// WriteOwner retains the first byte used by the Rust file lock protocol.
func WriteOwner(lock *base.FileLock, owner any) error {
	value, err := base.CompactJSON(owner)
	if err != nil {
		return err
	}
	file := lock.File()
	if err := file.Truncate(0); err != nil {
		return err
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(file, " %s\n", value); err != nil {
		return err
	}
	return file.Sync()
}
