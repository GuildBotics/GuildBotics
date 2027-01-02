package scheduler

import (
	"path/filepath"
	"strings"
	"testing"

	"guildbotics/go/internal/base"
)

func TestAttemptLimitAndRateLimitNoticesPreserveBudgetAndResetGuidance(t *testing.T) {
	for input, want := range map[string]int{"": 5, "oops": 5, "0": 1, " -8 ": 1, " 3 ": 3} {
		if value := AttemptLimit(input); value != want {
			t.Fatalf("%q: %d instead of %d", input, value, want)
		}
	}
	for _, lang := range []string{"ja", "en"} {
		for _, tc := range []struct{ at, hint, key string }{
			{"", "", "rate_limited_escalation"},
			{"invalid", "provider hint", "rate_limited_escalation_with_hint"},
			{"2026-01-01T00:00:00+00:00", "", "rate_limited_escalation_with_reset"},
		} {
			if got := rateLimitNotice(lang, tc.at, tc.hint); strings.HasPrefix(got, "commands.") ||
				strings.Contains(got, "%{") || tc.hint != "" && !strings.Contains(got, tc.hint) {
				t.Fatalf("%s %s: %q", lang, tc.key, got)
			}
		}
	}
}

func TestServiceSettingsAcceptBothEndpointsOfNumericLimits(t *testing.T) {
	ws := t.TempDir()
	path := filepath.Join(ws, ".guildbotics/local/service.yml")
	for _, row := range []struct {
		contents string
		min      uint16
		limit    uint8
	}{
		{"routine_interval_minutes: 1\nmax_consecutive_errors: 1\nmax_in_progress_tickets: 1\n", 1, 1},
		{"routine_interval_minutes: 1440\nmax_consecutive_errors: 20\nmax_in_progress_tickets: 20\n", 1440, 20},
	} {
		if err := base.AtomicWrite(path, []byte(row.contents)); err != nil {
			t.Fatal(err)
		}
		settings, err := ReadSettings(ws)
		if err != nil || settings.RoutineInterval != row.min || settings.ErrorLimit != row.limit || settings.TicketLimit != row.limit {
			t.Fatalf("%+v %v", settings, err)
		}
	}
	for _, invalid := range []string{"routine_interval_minutes: 0", "routine_interval_minutes: 1441", "max_consecutive_errors: 21", "max_in_progress_tickets: 0"} {
		if err := base.AtomicWrite(path, []byte(invalid)); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadSettings(ws); err == nil {
			t.Fatalf("accepted %q", invalid)
		}
	}
}
