// Package sampling observes resource usage during execution.
package sampling

import (
	"cmp"
	"sync"
	"time"
)

// Interval is how often a running operation is sampled.
const Interval = 500 * time.Millisecond

// Observe runs operation and, every Interval from its start until it
// returns, passes sample's result to record. It neither extends
// operation's time nor changes its cancellation: Observe returns as soon
// as operation does, and a sample still being taken then is dropped.
// record runs on another goroutine while operation runs and never after
// Observe returns, so it must not share state with operation. sample may
// still be finishing after Observe returns, so it must be safe to call
// again then.
func Observe[T, S any](operation func() T, sample func() S, record func(S)) T {
	var mu sync.Mutex
	stopped := false
	stop := make(chan struct{})
	go func() {
		ticker := time.NewTicker(Interval)
		defer ticker.Stop()
		for {
			value := sample()
			mu.Lock()
			if stopped {
				mu.Unlock()
				return
			}
			record(value)
			mu.Unlock()
			select {
			case <-stop:
				return
			case <-ticker.C:
			}
		}
	}()
	defer func() {
		mu.Lock()
		stopped = true
		mu.Unlock()
		close(stop)
	}()
	return operation()
}

// Usage is measured on the machine running the microVM. Missing counters
// are unknown even when the command succeeded.
type Usage struct {
	CPUMs              *uint64 `json:"cpu_ms"`
	GuestPeakMemoryMiB *uint64 `json:"guest_peak_memory_mib"`
	DurationMs         *uint64 `json:"duration_ms"`
}

// Resources combines the requested allocation and the actual guest usage.
type Resources struct {
	Runner    string `json:"runner"`
	CPUs      uint8  `json:"cpus"`
	MemoryMiB uint32 `json:"memory_mib"`
	Usage
}

// MaxKnown is the larger of a and b; unknown is less than any value.
func MaxKnown[T cmp.Ordered](a, b *T) *T {
	if a == nil || (b != nil && *b > *a) {
		return b
	}
	return a
}
