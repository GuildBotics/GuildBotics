// Package execution owns admission, member leases, and run settlement.
package execution

import (
	"context"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/observability"
)

var (
	ErrDraining  = errors.New("execution is draining")
	ErrLease     = errors.New("member lease is held")
	ErrDuplicate = errors.New("work already admitted")
)

type Boundary struct {
	force    context.Context
	cancel   context.CancelFunc
	mu       sync.Mutex
	active   map[string]Active
	pending  map[string]bool
	draining bool
	idle     chan struct{}
	running  int
}

type Active struct {
	ID      string         `json:"id"`
	Source  string         `json:"source"`
	Person  string         `json:"person_id"`
	Command string         `json:"command"`
	Started string         `json:"started_at"`
	Target  map[string]any `json:"target"`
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
	return b.running > 0
}

func (b *Boundary) Drain() <-chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.draining {
		b.draining = true
		b.idle = make(chan struct{})
		if b.running == 0 {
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
	if b.idle == drained && b.running == 0 {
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
	Workspace, Identity, Command string
	Record                       observability.RunRecord
	Redactor                     observability.Redactor
	Exclusive                    bool
	Now                          func() time.Time
	Log                          *slog.Logger
}

// Run holds the member lease through settlement, including after cancellation
// or a panic. Only the journal write of a manual run is best effort.
func (b *Boundary) Run(ctx context.Context, a Admission, run func(context.Context) observability.RunState) (err error) {
	b.mu.Lock()
	if b.draining {
		b.mu.Unlock()
		return ErrDraining
	}
	b.running++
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
		b.running--
		if b.draining && b.running == 0 {
			close(b.idle)
		}
	}()
	record := a.Record
	if record.WorkIdentity == nil {
		record.WorkIdentity = observability.WorkIdentity{"work_id": record.RunID}
	}
	writes := base.NewSharedWrites(a.Identity, a.Workspace)
	store := observability.OpenRunStore(a.Workspace)
	if a.Exclusive {
		path := filepath.Join(a.Workspace, ".guildbotics", "local", "run", "person-leases", record.MemberID+".lock")
		lease, err := TakeLock(ctx, path)
		if err != nil {
			return err
		}
		if lease == nil {
			return ErrLease
		}
		defer lease.Release()
		if err := WriteOwner(lease, map[string]any{
			"pid": os.Getpid(), "person_id": record.MemberID, "lease_id": strings.ReplaceAll(uuid.NewString(), "-", ""),
			"source": record.Source, "command": a.Redactor.Text(a.Command), "work_id": record.RunID,
			"run_id": record.RunID, "started_at": record.StartedAt,
		}); err != nil {
			return err
		}
	}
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
	b.mu.Lock()
	if b.active == nil {
		b.active = make(map[string]Active)
	}
	b.active[record.RunID] = Active{
		ID: record.RunID, Source: record.Source, Person: record.MemberID, Command: a.Redactor.Text(a.Command),
		Started: record.StartedAt, Target: target(record, a.Redactor),
	}
	b.mu.Unlock()
	state := observability.Cancelled
	defer func() {
		panicValue := recover()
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
		finish := writes.Transaction(func(writer *base.Writer) error {
			_, err := store.Finish(writer, record.RunID, observability.RunFinish{
				State: state, Summary: summary, Now: base.FormatRFC3339(a.Now()), Attributes: attributes,
			}, a.Redactor)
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
