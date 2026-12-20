package main

import (
	"testing"
	"time"
)

func TestRetryBoundsAndReset(t *testing.T) {
	for _, upper := range []bool{false, true} {
		draw := func(n time.Duration) time.Duration {
			if upper {
				return n - 1
			}
			return 0
		}
		delay := time.Second
		for i, seconds := range []time.Duration{1, 2, 4, 8, 16, 32, 60, 60} {
			wait, next := retry(delay, time.Minute-time.Nanosecond, draw)
			want := seconds * 800 * time.Millisecond
			if upper {
				want = min(time.Minute, seconds*1200*time.Millisecond)
			}
			if wait != want {
				t.Fatalf("step %d upper %t: got %v, want %v", i, upper, wait, want)
			}
			delay = next
		}
		wait, next := retry(delay, time.Minute, draw)
		if wait < 800*time.Millisecond || wait > 1200*time.Millisecond || next != 2*time.Second {
			t.Fatalf("after stable run: %v %v", wait, next)
		}
	}
}
