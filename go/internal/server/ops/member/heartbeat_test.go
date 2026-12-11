package member

import (
	"testing"
	"time"
)

func TestReceiverHeartbeatThrottlesDuplicatesAndRejectsUnsettledTime(t *testing.T) {
	h := NewReceiverHeartbeat(t.TempDir())
	start := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	save := func(status string, offset time.Duration) {
		t.Helper()
		at := start.Add(offset)
		if err := h.Save("local", "alex", "general", status, at, at); err != nil {
			t.Fatal(err)
		}
	}
	state := func(offset time.Duration) string { return h.State("local", "alex", "general", start.Add(offset)) }
	save("ready", 0)
	save("ready", 3*time.Second)
	if state(-time.Second) != "unavailable" || state(15*time.Second) != "ready" || state(16*time.Second) != "unavailable" {
		t.Fatal("repeat incorrectly refreshed the heartbeat")
	}
	save("catching_up", 4*time.Second)
	if state(4*time.Second) != "catching_up" {
		t.Fatal("transition hidden by throttling")
	}
}
