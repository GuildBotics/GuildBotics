package main

import (
	"os"
	"path/filepath"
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

func TestUpdateRetainsWorkerUntilStartup(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "guildbotics.exe")
	write := func(path, data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0700); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want string) {
		t.Helper()
		b, err := os.ReadFile(exe)
		if err != nil || string(b) != want {
			t.Fatal(string(b), err)
		}
	}
	write(exe, "old")
	if _, err := finishUpdate(exe, true); err == nil {
		t.Fatal("missing download")
	}
	check("old")
	for _, ready := range []bool{false, true} {
		write(exe+".next.exe", "new")
		if again, err := finishUpdate(exe, true); err != nil || !again {
			t.Fatal(err)
		}
		check("new")
		if ready {
			if err := os.Remove(exe + ".previous"); err != nil {
				t.Fatal(err)
			}
		}
		if again, err := finishUpdate(exe, false); err != nil || again {
			t.Fatal(err)
		}
		if ready {
			check("new")
		} else {
			check("old")
		}
	}
}
