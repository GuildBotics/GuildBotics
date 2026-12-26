package commands

import (
	"context"
	"encoding/json/jsontext"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
)

const (
	// ReceiptTTL is how long a receipt's ID is accepted, and how long its
	// result is kept once the run ended.
	ReceiptTTL = 24 * time.Hour
	// ReceiptCapacity is the most receipts kept at once.
	ReceiptCapacity = 256
	// MaxResult is the most of a run's answer a receipt keeps.
	MaxResult = 32 << 20
)

// Receipts are the runs a client asked for under an ID of its own, kept in
// this server process only: a client reads a run's result by its ID, and
// an ID that expired, belongs to another process or was evicted never
// starts work again.
type Receipts struct {
	// Now is the system clock; Time reads it once and counts on from there.
	Now     func() time.Time
	clock   sync.Once
	epoch   uint64
	started time.Time
	last    atomic.Uint64

	mu      sync.Mutex
	entries map[string]*receipt
	// retired is the latest issue time evicted; an ID issued no later is
	// never admitted.
	retired uint64
}

// receipt is an admitted ID: when it was issued, and its answer once the
// run ended.
type receipt struct {
	waitReason string
	issued     uint64
	result     *Answer
}

// Answer is what a run answered: its status and its body as JSON.
type Answer struct {
	Status int
	Body   jsontext.Value
}

// Time is now in nanoseconds since the Unix epoch, as a receipt's ID
// spells it: it keeps counting however the system clock is set, and no
// two calls answer the same.
func (r *Receipts) Time() uint64 {
	r.clock.Do(func() { r.epoch, r.started = uint64(r.Now().UnixNano()), time.Now() })
	now := r.epoch + uint64(time.Since(r.started))
	for {
		last := r.last.Load()
		next := max(now, last+1)
		if r.last.CompareAndSwap(last, next) {
			return next
		}
	}
}

// issuedAt is when id was issued, for a receipt of the server process
// instance that is still accepted now.
func issuedAt(id, instance string, now uint64) (uint64, bool) {
	if len(id) > 128 {
		return 0, false
	}
	tail, ok := strings.CutPrefix(id, instance+".")
	if !ok {
		return 0, false
	}
	issuedText, nonce, ok := strings.Cut(tail, ".")
	if !ok {
		return 0, false
	}
	if _, err := uuid.Parse(nonce); err != nil {
		return 0, false
	}
	issued, err := strconv.ParseUint(issuedText, 10, 64)
	if err != nil || issued > now || now-issued >= uint64(ReceiptTTL) {
		return 0, false
	}
	return issued, true
}

// prune drops the ended receipts that expired; the caller holds mu.
func (r *Receipts) prune(now uint64) {
	for id, entry := range r.entries {
		if entry.result != nil && now-min(now, entry.issued) >= uint64(ReceiptTTL) {
			delete(r.entries, id)
		}
	}
}

// admit keeps id as a run under way, making room by evicting the oldest
// ended receipt; the caller holds mu.
func (r *Receipts) admit(id, instance string, now uint64) *Refusal {
	missing := &Refusal{Status: http.StatusNotFound, Code: "command_result_missing"}
	issued, ok := issuedAt(id, instance, now)
	if !ok || issued <= r.retired {
		return missing
	}
	if r.entries == nil {
		r.entries = map[string]*receipt{}
	}
	if len(r.entries) >= ReceiptCapacity {
		oldest, at := "", uint64(0)
		for id, entry := range r.entries {
			if entry.result != nil && (oldest == "" || entry.issued < at) {
				oldest, at = id, entry.issued
			}
		}
		if oldest == "" {
			return &Refusal{Status: http.StatusTooManyRequests, Code: "command_results_full"}
		}
		// A delayed, previously unseen ID must not pass the new floor.
		if issued <= at {
			return missing
		}
		r.retired = max(r.retired, at)
		delete(r.entries, oldest)
	}
	r.entries[id] = &receipt{issued: issued}
	return nil
}

// Admit keeps id as a run under way for the server process instance: false
// with nil when id is kept already, or the refusal of an ID that may not
// start work.
func (r *Receipts) Admit(id, instance string) (bool, *Refusal) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.Time()
	r.prune(now)
	if _, ok := r.entries[id]; ok {
		return false, nil
	}
	if refusal := r.admit(id, instance, now); refusal != nil {
		return false, refusal
	}
	return true, nil
}

// Finish keeps the answer of id's run, unless id was evicted meanwhile.
func (r *Receipts) Finish(id string, answer Answer) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if entry, ok := r.entries[id]; ok {
		entry.result = &answer
	}
	r.prune(r.Time())
}

type waitKey struct{}

// WithReceipt lets placement report a temporary wait on this request.
func (r *Receipts) WithReceipt(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, waitKey{}, func(reason string) {
		r.mu.Lock()
		defer r.mu.Unlock()
		if entry := r.entries[id]; entry != nil {
			entry.waitReason = reason
		}
	})
}

// WaitReporter is nil for runs without a polling client.
func WaitReporter(ctx context.Context) func(string) {
	report, _ := ctx.Value(waitKey{}).(func(string))
	return report
}

// Read is the state of id's run as a client reads it, false for an ID not
// kept.
func (r *Receipts) Read(id string) (map[string]any, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prune(r.Time())
	entry, ok := r.entries[id]
	if !ok {
		return nil, false
	}
	if entry.result == nil {
		state := map[string]any{"request_id": id, "state": "running"}
		if entry.waitReason != "" {
			state["wait_reason"] = entry.waitReason
		}
		return state, true
	}
	return map[string]any{"request_id": id, "state": "finished", "status": entry.result.Status, "result": entry.result.Body}, true
}

// Kept is whether id is kept.
func (r *Receipts) Kept(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.entries[id]
	return ok
}
