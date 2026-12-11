package scheduler

import (
	"testing"
	"time"
)

func at(t *testing.T, value string) time.Time {
	t.Helper()
	result, err := time.Parse("2006-01-02 15:04", value)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestCronReplaysDeferredOccurrenceAndWaitsForTheNextBoundary(t *testing.T) {
	now := at(t, "2026-12-11 09:00")
	command, err := parseSchedule("fixture", "?(2-2) * * * *", now)
	if err != nil {
		t.Fatal(err)
	}
	cycle := func(minute int, want bool) {
		t.Helper()
		ready, err := command.ready(now.Add(time.Duration(minute) * time.Minute))
		if err != nil || ready != want {
			t.Fatalf("minute %d: %t %v", minute, ready, err)
		}
	}
	cycle(1, false)
	cycle(2, true)
	command.executed = false
	cycle(2, true)
	cycle(2, false)
	cycle(61, false)
	cycle(62, true)
}

func TestCronNamesAndCalendarModifiersAndLocalTime(t *testing.T) {
	for _, tc := range []struct{ rule, now, want string }{
		{"0 10 L FEB *", "2026-02-01 10:00", "2026-02-28 10:00"},
		{"0 10 1W AUG *", "2026-08-01 00:00", "2026-08-03 10:00"},
		{"0 10 * SEP MON#2", "2026-09-01 09:00", "2026-09-14 10:00"},
		{"0 10 * * 7", "2026-12-11 00:00", "2026-12-13 10:00"},
		{"0 10 25 * MON", "2026-12-11 00:00", "2026-12-14 10:00"},
	} {
		cron, err := parseSchedule("fixture", tc.rule, at(t, tc.now))
		if err != nil || !cron.boundary.Equal(at(t, tc.want)) {
			t.Fatalf("%s: %v %v", tc.rule, cron.boundary, err)
		}
	}
	for _, invalid := range []string{"0 0 0 * * *", "0 10 0 * *", "0 10 * * ?(4-7)", "0 10 * * mon#6", "0 10 * * */0"} {
		if _, err := parseSchedule("fixture", invalid, at(t, "2026-01-01 00:00")); err == nil {
			t.Errorf("accepted %q", invalid)
		}
	}
	location, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	if got := localTime(at(t, "2026-11-01 01:30"), location); got.UTC().Format(time.RFC3339) != "2026-11-01T05:30:00Z" {
		t.Errorf("ambiguous wall time: %v", got)
	}
	if got := localTime(at(t, "2026-03-08 02:30"), location); got.Format(time.RFC3339) != "2026-03-08T02:30:00Z" {
		t.Errorf("skipped wall time: %v", got)
	}
}

func TestScheduleRandomFieldsClampDayAndCountWeekdaysBackward(t *testing.T) {
	for _, tc := range []struct{ rule, boundary, want string }{
		{"?(15-15) ?(3-3) * * *", "2025-05-17 10:20", "2025-05-17 03:15"},
		{"* * * ?(2-2) *", "2025-03-31 23:31", "2025-02-28 23:31"},
		{"* * ?(31-31) * *", "2025-02-15 10:00", "2025-02-28 10:00"},
		{"* * * * ?(4-4)", "2025-05-19 12:00", "2025-05-15 12:00"},
	} {
		c, err := parseSchedule("fixture", tc.rule, at(t, "2025-01-01 00:00"))
		if err != nil {
			t.Fatal(err)
		}
		if stamp, err := c.sample(at(t, tc.boundary)); err != nil || !stamp.Equal(at(t, tc.want)) {
			t.Fatalf("%s: %v %v", tc.rule, stamp, err)
		}
	}
}
