package base

import (
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Times are written and read as Rust's chrono did, because records written
// by either version are read by the other and compared as text.

// Fraction is the number of fractional second digits FormatRFC3339Opts
// writes, as chrono's SecondsFormat.
type Fraction int

const (
	FractionNone Fraction = iota
	FractionMillis
	FractionMicros
	FractionNanos
	// FractionAuto writes 0, 3, 6 or 9 digits, the fewest that hold the
	// nanoseconds.
	FractionAuto
)

// FormatRFC3339 is chrono's to_rfc3339: the offset of t, written "+00:00"
// for UTC, never "Z", and 0, 3, 6 or 9 fractional digits.
func FormatRFC3339(t time.Time) string {
	return FormatRFC3339Opts(t, FractionAuto, false)
}

// FormatRFC3339Opts is chrono's to_rfc3339_opts: with useZ, a zero offset
// is written "Z". On a UTC time, FractionMillis with useZ is chrono's
// "%Y-%m-%dT%H:%M:%S%.3fZ", and FractionMicros its "%.6fZ".
func FormatRFC3339Opts(t time.Time, fraction Fraction, useZ bool) string {
	b := make([]byte, 0, 35)
	year := t.Year()
	if year >= 0 && year <= 9999 {
		b = appendDigits(b, year, 4)
	} else {
		// chrono's {:+05}: an explicit sign and at least four digits.
		if year < 0 {
			b, year = append(b, '-'), -year
		} else {
			b = append(b, '+')
		}
		b = appendDigits(b, year, 4)
	}
	b = append(b, '-')
	b = appendDigits(b, int(t.Month()), 2)
	b = append(b, '-')
	b = appendDigits(b, t.Day(), 2)
	b = append(b, 'T')
	b = appendDigits(b, t.Hour(), 2)
	b = append(b, ':')
	b = appendDigits(b, t.Minute(), 2)
	b = append(b, ':')
	b = appendDigits(b, t.Second(), 2)
	nano := t.Nanosecond()
	switch {
	case fraction == FractionMillis || fraction == FractionAuto && nano != 0 && nano%1_000_000 == 0:
		b = appendDigits(append(b, '.'), nano/1_000_000, 3)
	case fraction == FractionMicros || fraction == FractionAuto && nano != 0 && nano%1_000 == 0:
		b = appendDigits(append(b, '.'), nano/1_000, 6)
	case fraction == FractionNanos || fraction == FractionAuto && nano != 0:
		b = appendDigits(append(b, '.'), nano, 9)
	}
	_, offset := t.Zone()
	if useZ && offset == 0 {
		return string(append(b, 'Z'))
	}
	sign := byte('+')
	if offset < 0 {
		sign, offset = '-', -offset
	}
	// chrono rounds an offset's seconds to the nearest minute.
	minutes := (offset + 30) / 60
	b = appendDigits(append(b, sign), minutes/60, 2)
	b = appendDigits(append(b, ':'), minutes%60, 2)
	return string(b)
}

// FormatUTC writes t in UTC with a Go layout: the fixed forms chrono wrote
// with format, such as "%Y%m%dT%H%M%S%.6fZ" (layout
// "20060102T150405.000000Z") or "%Y-%m-%dT%H:%M:%S" ("2006-01-02T15:04:05").
// Go's ".000" truncates like chrono's "%.3f".
func FormatUTC(t time.Time, layout string) string {
	return t.UTC().Format(layout)
}

func appendDigits(b []byte, value, width int) []byte {
	digits := strconv.Itoa(value)
	for range width - len(digits) {
		b = append(b, '0')
	}
	return append(b, digits...)
}

var errRFC3339 = errors.New("not an RFC 3339 time")

// ParseRFC3339 is chrono's parse_from_rfc3339: "T", "t" or a space between
// date and time, "Z" or "z" for UTC, any number of fractional digits of
// which nine count, an offset up to ±23:59 with its colon. The result keeps
// the offset. A leap second (":60") is the last nanosecond before the next
// second, since Go's time has none.
func ParseRFC3339(s string) (time.Time, error) {
	if len(s) < 19 {
		return time.Time{}, errRFC3339
	}
	number := func(at, width int) int {
		value := 0
		for _, c := range []byte(s[at : at+width]) {
			if c < '0' || c > '9' {
				return -1
			}
			value = value*10 + int(c-'0')
		}
		return value
	}
	year, month, day := number(0, 4), number(5, 2), number(8, 2)
	hour, minute, second := number(11, 2), number(14, 2), number(17, 2)
	if year < 0 || s[4] != '-' || month < 0 || s[7] != '-' || day < 0 || !validDate(year, month, day) ||
		!strings.ContainsRune("tT ", rune(s[10])) || hour < 0 || s[13] != ':' || minute < 0 || s[16] != ':' || second < 0 {
		return time.Time{}, errRFC3339
	}
	rest, nano := s[19:], 0
	if strings.HasPrefix(rest, ".") {
		var ok bool
		if rest, nano, ok = scanFraction(rest[1:]); !ok {
			return time.Time{}, errRFC3339
		}
	}
	if hour > 23 || minute > 59 || second > 60 {
		return time.Time{}, errRFC3339
	}
	rest, offset, ok := scanOffset(rest, false, func(s string) (string, bool) {
		after, found := strings.CutPrefix(s, ":")
		return after, found
	})
	if !ok || rest != "" || offset <= -86400 || offset >= 86400 {
		return time.Time{}, errRFC3339
	}
	return clockTime(year, month, day, hour, minute, second, nano, time.FixedZone("", offset)), nil
}

// clockTime is the time at a validated wall clock, with a leap second as
// the nanosecond before the next second.
func clockTime(year, month, day, hour, minute, second, nano int, zone *time.Location) time.Time {
	if second == 60 {
		second, nano = 59, 999_999_999
	}
	return time.Date(year, time.Month(month), day, hour, minute, second, nano, zone)
}

func validDate(year, month, day int) bool {
	return month >= 1 && month <= 12 && day >= 1 &&
		day <= time.Date(year, time.Month(month)+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

// scanFraction reads chrono's fraction after the dot: at least one digit,
// the first nine counted, the rest skipped.
func scanFraction(s string) (string, int, bool) {
	digits := len(s) - len(strings.TrimLeft(s, "0123456789"))
	if digits == 0 {
		return s, 0, false
	}
	nano := 0
	for i := range 9 {
		nano *= 10
		if i < digits {
			nano += int(s[i] - '0')
		}
	}
	return s[digits:], nano, true
}

// scanOffset reads chrono's offset: "Z" or "z", or a sign (also U+2212),
// two digits of hours, what colon consumes, and two digits of minutes,
// which a permissive offset may leave out at the end of the text. It
// returns the offset in seconds.
func scanOffset(s string, permissive bool, colon func(string) (string, bool)) (string, int, bool) {
	if s != "" && (s[0] == 'Z' || s[0] == 'z') {
		return s[1:], 0, true
	}
	negative := false
	switch {
	case strings.HasPrefix(s, "+"):
		s = s[1:]
	case strings.HasPrefix(s, "-"):
		s, negative = s[1:], true
	case strings.HasPrefix(s, "−"):
		s, negative = s[len("−"):], true
	default:
		return s, 0, false
	}
	if len(s) < 2 || !isDigit(s[0]) || !isDigit(s[1]) {
		return s, 0, false
	}
	hours := int(s[0]-'0')*10 + int(s[1]-'0')
	s, ok := colon(s[2:])
	if !ok {
		return s, 0, false
	}
	minutes := 0
	switch {
	case len(s) >= 2 && s[0] >= '0' && s[0] <= '5' && isDigit(s[1]):
		minutes, s = int(s[0]-'0')*10+int(s[1]-'0'), s[2:]
	case len(s) >= 2 || !permissive || len(s) == 1:
		return s, 0, false
	}
	seconds := hours*3600 + minutes*60
	if negative {
		seconds = -seconds
	}
	return s, seconds, true
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func trimSpaceStart(s string) string { return strings.TrimLeftFunc(s, unicode.IsSpace) }
