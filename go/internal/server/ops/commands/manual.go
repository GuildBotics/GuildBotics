package commands

import (
	"context"
	"net/http"
	"sync"

	"guildbotics/go/internal/environment"
)

// Slot tracks manual runs until they settle, for cancellation by their requester or the owner.
type Slot struct {
	mu      sync.Mutex
	running map[*holder]bool
}

// holder is the run holding the slot: its trace and ID once it started,
// the receipt and CLI authorization it was asked with, and its
// cancellation.
type holder struct {
	id, consent  string
	receipt      *string
	cancellation *environment.RunCancellation
	released     chan struct{}
}

// Place is a run's hold of the slot.
type Place struct {
	slot   *Slot
	holder *holder
	once   sync.Once
}

// Take registers a manual run and its cancellation.
func (s *Slot) Take(receipt *string, consent string) (*Place, *Refusal) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if receipt != nil {
		for run := range s.running {
			if run.receipt != nil && *run.receipt == *receipt {
				return nil, &Refusal{Status: http.StatusConflict, Code: "execution_duplicate"}
			}
		}
	}
	if s.running == nil {
		s.running = make(map[*holder]bool)
	}
	run := &holder{receipt: receipt, consent: consent,
		cancellation: new(environment.RunCancellation), released: make(chan struct{})}
	s.running[run] = true
	return &Place{slot: s, holder: run}, nil
}

// Cancel cancels the run that holds the slot as id, its ID or its receipt,
// asked by the CLI authorization consent ("" for the owner), and waits
// until the run let the slot go; the run's receipt, if any.
func (s *Slot) Cancel(ctx context.Context, id, consent string) (*string, *Refusal) {
	s.mu.Lock()
	var running *holder
	for run := range s.running {
		if run.id != "" && (run.id == id || run.receipt != nil && *run.receipt == id) {
			running = run
			break
		}
	}
	if running == nil {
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
func (p *Place) Hold(id string) {
	p.slot.mu.Lock()
	defer p.slot.mu.Unlock()
	p.holder.id = id
}

// Cancellation is the cancellation the run holding the place obeys.
func (p *Place) Cancellation() *environment.RunCancellation { return p.holder.cancellation }

// Release lets the slot go, once.
func (p *Place) Release() {
	p.once.Do(func() {
		p.slot.mu.Lock()
		defer p.slot.mu.Unlock()
		delete(p.slot.running, p.holder)
		close(p.holder.released)
	})
}
