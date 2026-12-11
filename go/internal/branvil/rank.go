package branvil

import "strings"

// Card ranks are strings over 0-9a-z that sort lexicographically, with a new
// rank always available between two neighbours (fractional indexing), so a
// move rewrites one card only. Ranks are shown as `0|<digits>`.

const (
	rankDigits = "0123456789abcdefghijklmnopqrstuvwxyz"
	rankPrefix = "0|"
)

func rankDigit(c byte) int {
	return max(strings.IndexByte(rankDigits, c), 0)
}

// rankMidpoint is a key strictly between a and b ("" is below everything,
// hasB false above). Keys never end in 0, which keeps a key available below
// every key.
func rankMidpoint(a, b string, hasB bool) string {
	if hasB {
		n := 0
		for n < len(b) && digitAt(a, n) == b[n] {
			n++
		}
		if n > 0 {
			return b[:n] + rankMidpoint(tail(a, n), b[n:], true)
		}
	}
	da, db := 0, len(rankDigits)
	if a != "" {
		da = rankDigit(a[0])
	}
	if hasB && b != "" {
		db = rankDigit(b[0])
	}
	if db-da > 1 {
		return string(rankDigits[(da+db)/2])
	}
	if hasB && len(b) > 1 {
		return b[:1]
	}
	return string(rankDigits[da]) + rankMidpoint(tail(a, 1), "", false)
}

func digitAt(s string, i int) byte {
	if i < len(s) {
		return s[i]
	}
	return '0'
}

func tail(s string, n int) string {
	if n >= len(s) {
		return ""
	}
	return s[n:]
}

// rankBetween is a rank between two ranks; "" is no neighbour on that side.
// Neighbours out of order (never written by Branvil) fall back to "after
// before".
func rankBetween(before, after string) string {
	a := strings.TrimPrefix(before, rankPrefix)
	b := strings.TrimPrefix(after, rankPrefix)
	hasB := after != "" && a < b
	return rankPrefix + rankMidpoint(a, b, hasB)
}
