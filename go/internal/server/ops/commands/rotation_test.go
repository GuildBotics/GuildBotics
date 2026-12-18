package commands

import (
	"testing"
	"time"
)

func TestRotationAtContextLimit(t *testing.T) {
	record := map[string]any{"input_tokens": 999999.0, "output_tokens": 2.0, "context_size_tokens": 1000.0}
	for used, want := range map[float64]string{899: "", 900: "context_limit", 901: "context_limit"} {
		record["context_used_tokens"] = used
		if got := rotationReason(record, time.Time{}); got != want {
			t.Errorf("used %v: got %q, want %q", used, got, want)
		}
	}
}
