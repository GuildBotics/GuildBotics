package commands

import (
	"context"
	"net/http"
	"sync"

	"guildbotics/go/internal/environment"
)

// Slot is the Hub's single place for a manual run that writes: the run
// holds it until it has settled, and only the person who started it, or the
// owner, cancels it.
type Slot struct {
	mu      sync.Mutex
	running *holder
}

// holder is the run holding the slot: its trace and ID once it started,
// the receipt and CLI authorization it was asked with, and its
// cancellation.
type holder struct {
	trace, id, consent string
	receipt            *string
	cancellation       *environment.RunCancellation
	released           chan struct{}
}

// Place is a run's hold of the slot.
type Place struct {
	slot   *Slot
	holder *holder
	once   sync.Once
}

// Take takes the slot for a run asked with receipt (nil for none) by the
// CLI authorization consent ("" for the owner). When another run holds it,
// the refusal names that run.
func (s *Slot) Take(receipt *string, consent string) (*Place, *Refusal) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if running := s.running; running != nil {
		busy := &Refusal{Status: http.StatusConflict, Code: "command_already_running",
			Context: map[string]any{"trace_id": running.trace}}
		if running.id != "" {
			busy.Key, busy.Params = "app_api.errors.command_already_running_with_id", []string{"id", running.id}
		}
		return nil, busy
	}
	s.running = &holder{receipt: receipt, consent: consent,
		cancellation: new(environment.RunCancellation), released: make(chan struct{})}
	return &Place{slot: s, holder: s.running}, nil
}

// Cancel cancels the run that holds the slot as id, its ID or its receipt,
// asked by the CLI authorization consent ("" for the owner), and waits
// until the run let the slot go; the run's receipt, if any.
func (s *Slot) Cancel(ctx context.Context, id, consent string) (*string, *Refusal) {
	s.mu.Lock()
	running := s.running
	if running == nil || running.id == "" || running.id != id && (running.receipt == nil || *running.receipt != id) {
		s.mu.Unlock()
		return nil, &Refusal{Status: http.StatusNotFound, Code: "command_run_not_active"}
	}
	if consent != "" && running.consent != consent {
		s.mu.Unlock()
		return nil, &Refusal{Status: http.StatusForbidden, Code: "command_run_cancel_forbidden"}
	}
	if !running.cancellation.Cancel() {
		s.mu.Unlock()
		return nil, &Refusal{Status: http.StatusConflict, Code: "command_run_finishing"}
	}
	s.mu.Unlock()
	select {
	case <-running.released:
	case <-ctx.Done():
	}
	return running.receipt, nil
}

// Hold names the run holding the place, once it started: its trace and ID.
func (p *Place) Hold(trace, id string) {
	p.slot.mu.Lock()
	defer p.slot.mu.Unlock()
	p.holder.trace, p.holder.id = trace, id
}

// Cancellation is the cancellation the run holding the place obeys.
func (p *Place) Cancellation() *environment.RunCancellation { return p.holder.cancellation }

// Release lets the slot go, once.
func (p *Place) Release() {
	p.once.Do(func() {
		p.slot.mu.Lock()
		defer p.slot.mu.Unlock()
		if p.slot.running == p.holder {
			p.slot.running = nil
		}
		close(p.holder.released)
	})
}
