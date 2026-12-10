package observability

import (
	"fmt"
	"time"

	"guildbotics/go/internal/base"
)

// parseRFC3339 is chrono's parse_from_rfc3339, keeping the offset.
func parseRFC3339(s string) (time.Time, bool) {
	t, err := base.ParseRFC3339(s)
	return t, err == nil
}

// timestamp is v's key read as an RFC 3339 time.
func timestamp(v any, key string) (time.Time, bool) {
	s, ok := asString(get(v, key))
	if !ok {
		return time.Time{}, false
	}
	return parseRFC3339(s)
}

// recordTime reads a record's time as the screens do: RFC 3339 in its own
// offset, else a time without one as UTC.
func recordTime(s string) (time.Time, bool) {
	if t, ok := parseRFC3339(s); ok {
		return t, true
	}
	return base.ParseTimestamp(s)
}

// ParseTimestamp reads a record's time as the Python screens do:
// recordTime within the years 1 to 9999, cut to microseconds.
func ParseTimestamp(value string) (time.Time, bool) {
	t, ok := recordTime(value)
	if !ok || t.Year() < 1 || t.Year() > 9999 {
		return time.Time{}, false
	}
	return t.Truncate(time.Microsecond), true
}

// IsoTimestamp is Python's isoformat of the time in its own offset.
func IsoTimestamp(value time.Time) string {
	result := value.Format("2006-01-02T15:04:05")
	if micros := value.Nanosecond() / 1000; micros != 0 {
		result += fmt.Sprintf(".%06d", micros)
	}
	return result + value.Format("-07:00")
}

// rfc3339Micros is chrono's to_rfc3339_opts(SecondsFormat::Micros, useZ).
func rfc3339Micros(t time.Time, useZ bool) string {
	return base.FormatRFC3339Opts(t, base.FractionMicros, useZ)
}
