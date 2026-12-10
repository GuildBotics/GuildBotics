package base

import (
	"testing"
	"time"
)

// The expected texts are chrono 0.4.45's outputs for the same instants.
func TestTimesAreWrittenAsChronoWroteThem(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		unix                   int64
		nano, offset           int
		auto, secsZ, millis    string
		micros, microsZ, nanos string
	}{
		{1767323045, 0, 0, "2026-01-02T03:04:05+00:00", "2026-01-02T03:04:05Z", "2026-01-02T03:04:05.000+00:00",
			"2026-01-02T03:04:05.000000+00:00", "2026-01-02T03:04:05.000000Z", "2026-01-02T03:04:05.000000000+00:00"},
		{1767323045, 123000000, 0, "2026-01-02T03:04:05.123+00:00", "2026-01-02T03:04:05Z", "2026-01-02T03:04:05.123+00:00",
			"2026-01-02T03:04:05.123000+00:00", "2026-01-02T03:04:05.123000Z", "2026-01-02T03:04:05.123000000+00:00"},
		{1767323045, 123456000, 32400, "2026-01-02T12:04:05.123456+09:00", "2026-01-02T12:04:05+09:00", "2026-01-02T12:04:05.123+09:00",
			"2026-01-02T12:04:05.123456+09:00", "2026-01-02T12:04:05.123456+09:00", "2026-01-02T12:04:05.123456000+09:00"},
		{1767323045, 123456789, -19800, "2026-01-01T21:34:05.123456789-05:30", "2026-01-01T21:34:05-05:30", "2026-01-01T21:34:05.123-05:30",
			"2026-01-01T21:34:05.123456-05:30", "2026-01-01T21:34:05.123456-05:30", "2026-01-01T21:34:05.123456789-05:30"},
		// An offset's seconds round to the nearest minute.
		{1767323045, 5, 3629, "2026-01-02T04:04:34.000000005+01:00", "2026-01-02T04:04:34+01:00", "2026-01-02T04:04:34.000+01:00",
			"2026-01-02T04:04:34.000000+01:00", "2026-01-02T04:04:34.000000+01:00", "2026-01-02T04:04:34.000000005+01:00"},
		{1767323045, 0, 3630, "2026-01-02T04:04:35+01:01", "2026-01-02T04:04:35+01:01", "2026-01-02T04:04:35.000+01:01",
			"2026-01-02T04:04:35.000000+01:01", "2026-01-02T04:04:35.000000+01:01", "2026-01-02T04:04:35.000000000+01:01"},
		// Years outside 0 to 9999 carry their sign.
		{485205593555, 0, 0, "+17345-07-21T11:32:35+00:00", "+17345-07-21T11:32:35Z", "+17345-07-21T11:32:35.000+00:00",
			"+17345-07-21T11:32:35.000000+00:00", "+17345-07-21T11:32:35.000000Z", "+17345-07-21T11:32:35.000000000+00:00"},
		{-62198755200, 0, 0, "-0001-01-01T00:00:00+00:00", "-0001-01-01T00:00:00Z", "-0001-01-01T00:00:00.000+00:00",
			"-0001-01-01T00:00:00.000000+00:00", "-0001-01-01T00:00:00.000000Z", "-0001-01-01T00:00:00.000000000+00:00"},
	} {
		at := time.Unix(c.unix, int64(c.nano)).In(time.FixedZone("", c.offset))
		for _, got := range []struct{ got, want string }{
			{FormatRFC3339(at), c.auto},
			{FormatRFC3339Opts(at, FractionAuto, false), c.auto},
			{FormatRFC3339Opts(at, FractionNone, true), c.secsZ},
			{FormatRFC3339Opts(at, FractionMillis, false), c.millis},
			{FormatRFC3339Opts(at, FractionMicros, false), c.micros},
			{FormatRFC3339Opts(at, FractionMicros, true), c.microsZ},
			{FormatRFC3339Opts(at, FractionNanos, false), c.nanos},
		} {
			if got.got != got.want {
				t.Errorf("%d.%09d%+d: got %s, want %s", c.unix, c.nano, c.offset, got.got, got.want)
			}
		}
	}
}

func TestFixedLayoutsWriteTheChronoForms(t *testing.T) {
	t.Parallel()
	at := time.Unix(1767323045, 123456789).In(time.FixedZone("", 32400))
	for _, c := range []struct{ chrono, layout, want string }{
		{"%Y-%m-%dT%H:%M:%S%.3fZ", "2006-01-02T15:04:05.000Z", "2026-01-02T03:04:05.123Z"},
		{"%Y-%m-%dT%H:%M:%S%.6fZ", "2006-01-02T15:04:05.000000Z", "2026-01-02T03:04:05.123456Z"},
		{"%Y%m%dT%H%M%S%.3fZ", "20060102T150405.000Z", "20260102T030405.123Z"},
		{"%Y%m%dT%H%M%S%.6fZ", "20060102T150405.000000Z", "20260102T030405.123456Z"},
		{"%Y-%m-%dT%H:%M:%S", "2006-01-02T15:04:05", "2026-01-02T03:04:05"},
		{"%Y-%m-%d", "2006-01-02", "2026-01-02"},
	} {
		if got := FormatUTC(at, c.layout); got != c.want {
			t.Errorf("%s: got %s, want %s", c.chrono, got, c.want)
		}
	}
	if got := FormatRFC3339Opts(at.UTC(), FractionMillis, true); got != "2026-01-02T03:04:05.123Z" {
		t.Errorf("milliseconds with Z: %s", got)
	}
}

// The accepted texts and their values are chrono 0.4.45's parse_from_rfc3339.
func TestRFC3339IsReadAsChronoReadIt(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ text, want string }{
		{"2026-01-02T03:04:05Z", "2026-01-02T03:04:05.000000000+00:00"},
		{"2026-01-02t03:04:05.5z", "2026-01-02T03:04:05.500000000+00:00"},
		{"2026-01-02 03:04:05+09:00", "2026-01-02T03:04:05.000000000+09:00"},
		{"2026-01-02T03:04:05.1234567891234−05:30", "2026-01-02T03:04:05.123456789-05:30"},
		{"2026-01-02T03:04:05+23:59", "2026-01-02T03:04:05.000000000+23:59"},
		{"2026-01-02T03:04:05+24:00", ""},
		{"2026-02-29T00:00:00Z", ""},
		{"2026-01-02T03:04:05+0900", ""},
		{"2026-01-02T03:04:05", ""},
		{"2026-01-02T03:04:05.Z", ""},
		{"2026-01-02T03:04:05Z ", ""},
		{"2026-01-02T03:04Z", ""},
	} {
		got, err := ParseRFC3339(c.text)
		if c.want == "" {
			if err == nil {
				t.Errorf("%q was read as %v", c.text, got)
			}
		} else if err != nil || FormatRFC3339Opts(got, FractionNanos, false) != c.want {
			t.Errorf("%q: got %v, %v, want %s", c.text, got, err, c.want)
		}
	}
	// Go's time has no leap second: chrono's 12:00:60.5 is the last
	// nanosecond before 12:01.
	if got, err := ParseRFC3339("2026-01-02T12:00:60.5Z"); err != nil || !got.Equal(time.Date(2026, 1, 2, 12, 0, 59, 999_999_999, time.UTC)) {
		t.Errorf("leap second: %v, %v", got, err)
	}
}
