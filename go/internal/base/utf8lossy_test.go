package base

import "testing"

// The expected texts are Rust's String::from_utf8_lossy for the same bytes.
func TestUTF8LossyReplacesEachMaximalInvalidSubpart(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ in, want string }{
		{"Hello \xF0\x90\x80W", "Hello �W"},
		{"\xF0\x90\x80", "�"},
		{"\xE0\x80", "��"},
		{"\xED\xA0\x80", "���"},
		{"\xF4\x90\x80\x80", "����"},
		{"\xC0\xAF", "��"},
		{"\xF1\x80\x80AA", "�AA"},
		{"\xE2\x82\xAC\x80", "€�"},
		{"a\xC3", "a�"},
		{"\xE1\xBF", "�"},
		{"\xFF", "�"},
		{"�", "�"},
	} {
		if got := UTF8Lossy([]byte(c.in)); got != c.want {
			t.Errorf("%q: got %q, want %q", c.in, got, c.want)
		}
	}
}
