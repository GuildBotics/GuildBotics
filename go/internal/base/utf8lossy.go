package base

import "unicode/utf8"

// UTF8Lossy is Rust's String::from_utf8_lossy: each maximal invalid
// subpart (a lead byte and the continuation bytes that still fit it)
// becomes one U+FFFD. strings.ToValidUTF8 replaces a whole invalid run,
// and utf8.DecodeRune each byte.
func UTF8Lossy(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	out := make([]byte, 0, len(b)+8)
	for len(b) > 0 {
		r, size := utf8.DecodeRune(b)
		if r != utf8.RuneError || size > 1 {
			out, b = append(out, b[:size]...), b[size:]
			continue
		}
		out, b = utf8.AppendRune(out, utf8.RuneError), b[invalidSubpart(b):]
	}
	return string(out)
}

// invalidSubpart is the length of the maximal invalid subpart at the start
// of b, which does not start a valid character.
func invalidSubpart(b []byte) int {
	need, low, high := 0, byte(0x80), byte(0xBF)
	switch c := b[0]; {
	case c >= 0xC2 && c <= 0xDF:
		need = 1
	case c == 0xE0:
		need, low = 2, 0xA0
	case c == 0xED:
		need, high = 2, 0x9F
	case c >= 0xE1 && c <= 0xEF:
		need = 2
	case c == 0xF0:
		need, low = 3, 0x90
	case c == 0xF4:
		need, high = 3, 0x8F
	case c >= 0xF1 && c <= 0xF3:
		need = 3
	}
	n := 1
	for ; n <= need && n < len(b) && b[n] >= low && b[n] <= high; n++ {
		low, high = 0x80, 0xBF
	}
	return n
}
