package scheduler

import (
	"crypto/rand"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"time"
)

type interval struct{ min, max int }

var cronRanges = [5]interval{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 7}}
var cronNames = [5][]string{nil, nil, nil, {"JAN", "FEB", "MAR", "APR", "MAY", "JUN", "JUL", "AUG", "SEP", "OCT", "NOV", "DEC"}, {"SUN", "MON", "TUE", "WED", "THU", "FRI", "SAT"}}

type field struct {
	values      uint64
	any, last   bool
	nearest     []int
	nth         [7]uint8
	lastWeekday uint8
}

func (f field) has(n int) bool { return f.values&(1<<n) != 0 }

type scheduled struct {
	line, spec, key string
	unsettled       []time.Time
	fields          [5]field
	random          [5]*interval
	boundary, due   time.Time
	executed        bool
}

func parseSchedule(line, spec string, now time.Time) (scheduled, error) {
	s := scheduled{line: line, spec: spec, key: scheduleKey(line + "\x00" + spec)}
	parts := strings.Fields(strings.ToUpper(spec))
	if len(parts) != len(s.fields) {
		return s, fmt.Errorf("exactly 5 fields required")
	}
	for i, part := range parts {
		r := cronRanges[i]
		if i == 4 {
			r.max = 6
		}
		switch {
		case part == "?":
			s.random[i] = &r
		case strings.HasPrefix(part, "?(") && strings.HasSuffix(part, ")"):
			low, high, found := strings.Cut(part[2:len(part)-1], "-")
			a, e1 := strconv.Atoi(low)
			b, e2 := strconv.Atoi(high)
			if !found || e1 != nil || e2 != nil || a < r.min || b > r.max || a > b {
				return s, fmt.Errorf("invalid random range")
			}
			s.random[i] = &interval{a, b}
		}
		if random := s.random[i]; random != nil {
			part = strconv.Itoa(random.max)
		}
		f, err := parseField(i, part)
		if err != nil {
			return s, err
		}
		s.fields[i] = f
	}
	return s, s.advance(now)
}

func fieldNumber(i int, word string) (int, bool) {
	for j, name := range cronNames[i] {
		if word == name {
			return j + cronRanges[i].min, true
		}
	}
	r := cronRanges[i]
	n, err := strconv.Atoi(word)
	return n, err == nil && n >= r.min && n <= r.max
}

func parseField(i int, rule string) (field, error) {
	f := field{any: rule == "*"}
	invalid := fmt.Errorf("invalid cron field %d", i+1)
	for entry := range strings.SplitSeq(rule, ",") {
		switch {
		case i == 2 && entry == "L":
			f.last = true
		case i == 2 && strings.HasSuffix(entry, "W"):
			n, ok := fieldNumber(i, strings.TrimSuffix(entry, "W"))
			if !ok {
				return f, invalid
			}
			f.nearest = append(f.nearest, n)
		case i == 4 && strings.HasSuffix(entry, "L") && len(entry) > 1:
			n, ok := fieldNumber(i, strings.TrimSuffix(entry, "L"))
			if !ok {
				return f, invalid
			}
			f.lastWeekday |= 1 << (n % 7)
		case i == 4 && strings.Contains(entry, "#"):
			day, occurrence, _ := strings.Cut(entry, "#")
			n, ok := fieldNumber(i, day)
			k, err := strconv.Atoi(occurrence)
			if !ok || err != nil || k < 1 || k > 5 {
				return f, invalid
			}
			f.nth[n%7] |= 1 << (k - 1)
		default:
			span, stride, stepping := strings.Cut(entry, "/")
			step := 1
			if stepping {
				n, err := strconv.Atoi(stride)
				r := cronRanges[i]
				if err != nil || n < 1 || n > r.max-r.min+1 {
					return f, invalid
				}
				step = n
			}
			lo, hi := cronRanges[i].min, cronRanges[i].max
			if span != "*" {
				low, high, ranged := strings.Cut(span, "-")
				n, ok := fieldNumber(i, low)
				if !ok {
					return f, invalid
				}
				lo = n
				if ranged {
					hi, ok = fieldNumber(i, high)
					if !ok || hi < lo {
						return f, invalid
					}
				} else if !stepping {
					hi = lo
				}
			}
			for n := lo; n <= hi; n += step {
				if i == 4 {
					f.values |= 1 << (n % 7)
				} else {
					f.values |= 1 << n
				}
			}
		}
	}
	return f, nil
}

func lastDay(t time.Time) int {
	return time.Date(t.Year(), t.Month()+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

func (s *scheduled) matchesDate(t time.Time) bool {
	if !s.fields[3].has(int(t.Month())) {
		return false
	}
	dom, dow := s.fields[2], s.fields[4]
	last := lastDay(t)
	day, weekday := t.Day(), int(t.Weekday())
	dateMatch := dom.has(day) || dom.last && day == last
	for _, n := range dom.nearest {
		if n > last {
			continue
		}
		at := t.AddDate(0, 0, n-day)
		switch at.Weekday() {
		case time.Saturday:
			if n == 1 {
				n += 2
			} else {
				n--
			}
		case time.Sunday:
			if n == last {
				n -= 2
			} else {
				n++
			}
		}
		dateMatch = dateMatch || n == day
	}
	weekdayMatch := dow.has(weekday) || (dow.lastWeekday&(1<<weekday) != 0 && day+7 > last) ||
		dow.nth[weekday]&(1<<((day-1)/7)) != 0
	if dom.any {
		return weekdayMatch
	}
	if dow.any {
		return dateMatch
	}
	return dateMatch || weekdayMatch
}

func (s *scheduled) advance(after time.Time) error {
	start := after.Truncate(time.Minute).Add(time.Minute)
	day := start.Truncate(24 * time.Hour)
	// The Gregorian calendar repeats every 400 years. The common case
	// only visits days up to the next occurrence.
	limit := day.AddDate(400, 0, 0)
	for ; day.Before(limit); day = day.AddDate(0, 0, 1) {
		if !s.matchesDate(day) {
			continue
		}
		for hour := 0; hour < 24; hour++ {
			if !s.fields[1].has(hour) {
				continue
			}
			for minute := 0; minute < 60; minute++ {
				if !s.fields[0].has(minute) {
					continue
				}
				at := day.Add(time.Duration(hour)*time.Hour + time.Duration(minute)*time.Minute)
				if at.Before(start) {
					continue
				}
				s.boundary = at
				due, err := s.sample(at)
				s.due, s.executed = due, false
				return err
			}
		}
	}
	return fmt.Errorf("cron has no next occurrence")
}

func (s *scheduled) sample(t time.Time) (time.Time, error) {
	for i, r := range s.random {
		if r == nil {
			continue
		}
		draw, err := rand.Int(rand.Reader, big.NewInt(int64(r.max-r.min+1)))
		if err != nil {
			return time.Time{}, err
		}
		value := r.min + int(draw.Int64())
		y, m, d := t.Date()
		h, minute := t.Hour(), t.Minute()
		switch i {
		case 0:
			minute = value
		case 1:
			h = value
		case 2:
			d = min(value, lastDay(t))
		case 3:
			m = time.Month(value)
			d = min(d, time.Date(y, m+1, 0, 0, 0, 0, 0, time.UTC).Day())
		case 4:
			d -= (int(t.Weekday()) + 7 - value) % 7
		}
		t = time.Date(y, m, d, h, minute, 0, 0, time.UTC)
	}
	return t, nil
}

func (s *scheduled) ready(now time.Time) (bool, error) {
	if s.executed && !now.Before(s.boundary) {
		if err := s.advance(s.boundary); err != nil {
			return false, err
		}
	}
	if s.executed || now.Before(s.due) {
		return false, nil
	}
	s.executed = true
	return true, nil
}

func wallTime(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), time.UTC)
}

func localTime(wall time.Time, location *time.Location) time.Time {
	// Find both sides of an offset transition. Validate each candidate
	// against the original wall fields before choosing the earlier one.
	var earlier time.Time
	for _, around := range []time.Time{wall.Add(-24 * time.Hour), wall, wall.Add(24 * time.Hour)} {
		_, offset := around.In(location).Zone()
		candidate := wall.Add(-time.Duration(offset) * time.Second).In(location)
		if wallTime(candidate).Equal(wall) && (earlier.IsZero() || candidate.Before(earlier)) {
			earlier = candidate
		}
	}
	if earlier.IsZero() {
		return wall
	}
	return earlier
}
