package branvil

import (
	"context"
	"sync"
)

// Change notifications for the GUI. Events only say what changed; a
// subscriber that falls behind gets a reset and refetches. Every
// subscription ends when the service starts shutting down, so the
// long-lived event streams never hold a graceful shutdown open.

// eventCapacity is how many changes a subscriber may fall behind.
const eventCapacity = 256

// Change is what changed.
type Change struct {
	Kind  string      `json:"kind"`
	Path  string      `json:"path"`
	ID    string      `json:"id"`
	Actor *MemberKind `json:"actor"`
}

// Notice is what a subscriber receives: a change, or a reset when changes
// were missed.
type Notice struct {
	Change Change
	Reset  bool
}

// Events fans the changes out to the subscribers.
type Events struct {
	mu     sync.Mutex
	subs   map[*Subscription]struct{}
	closed bool
	done   chan struct{}
}

// NewEvents makes an open fan-out.
func NewEvents() *Events {
	return &Events{subs: map[*Subscription]struct{}{}, done: make(chan struct{})}
}

// Publish tells the subscribers of a change no member made.
func (e *Events) Publish(kind, path, id string) { e.PublishAs(kind, path, id, nil) }

// PublishAs tells the subscribers of a change a member of the kind actor made.
func (e *Events) PublishAs(kind, path, id string, actor *MemberKind) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for s := range e.subs {
		s.push(Change{Kind: kind, Path: path, ID: id, Actor: actor})
	}
}

// Close ends every subscription, present and future.
func (e *Events) Close() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.closed {
		e.closed = true
		close(e.done)
	}
}

// Subscribe receives the changes published from now on, until Close; the
// subscriber cancels it when done.
func (e *Events) Subscribe() *Subscription {
	s := &Subscription{events: e, ready: make(chan struct{}, 1)}
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.closed {
		e.subs[s] = struct{}{}
	}
	return s
}

// Subscription is one subscriber's queue.
type Subscription struct {
	events *Events
	mu     sync.Mutex
	queue  []Change
	lagged bool
	ready  chan struct{}
}

func (s *Subscription) push(c Change) {
	s.mu.Lock()
	s.queue = append(s.queue, c)
	if len(s.queue) > eventCapacity {
		s.queue = s.queue[len(s.queue)-eventCapacity:]
		s.lagged = true
	}
	s.mu.Unlock()
	select {
	case s.ready <- struct{}{}:
	default:
	}
}

// Next waits for the next notice; false when the events closed or ctx ended.
func (s *Subscription) Next(ctx context.Context) (Notice, bool) {
	for {
		select {
		case <-s.events.done:
			return Notice{}, false
		default:
		}
		s.mu.Lock()
		switch {
		case s.lagged:
			s.lagged = false
			s.mu.Unlock()
			return Notice{Reset: true}, true
		case len(s.queue) > 0:
			c := s.queue[0]
			s.queue = s.queue[1:]
			s.mu.Unlock()
			return Notice{Change: c}, true
		}
		s.mu.Unlock()
		select {
		case <-s.ready:
		case <-s.events.done:
			return Notice{}, false
		case <-ctx.Done():
			return Notice{}, false
		}
	}
}

// Cancel stops the subscription.
func (s *Subscription) Cancel() {
	s.events.mu.Lock()
	defer s.events.mu.Unlock()
	delete(s.events.subs, s)
}
