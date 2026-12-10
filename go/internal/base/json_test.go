package base

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"math"
	"strings"
	"testing"
)

func TestSharedJSONIsSortedIndentedAndEndsInANewline(t *testing.T) {
	t.Parallel()
	type record struct {
		B uint8  `json:"b"`
		A string `json:"a"`
	}
	for _, c := range []struct {
		value any
		want  string
	}{
		{record{B: 1, A: "名"}, "{\n  \"a\": \"名\",\n  \"b\": 1\n}\n"},
		{map[string]any{"z": map[string]any{"b": 1, "a": "名"}, "a": 0},
			"{\n  \"a\": 0,\n  \"z\": {\n    \"a\": \"名\",\n    \"b\": 1\n  }\n}\n"},
		{map[string]any{"e": map[string]any{}, "l": []any{}, "n": []any{1, nil}},
			"{\n  \"e\": {},\n  \"l\": [],\n  \"n\": [\n    1,\n    null\n  ]\n}\n"},
		{1, "1\n"},
		// Keys in byte order, not code point order of UTF-16.
		{map[string]any{"｡": 1, "\U0001F600": 2, "B": 3, "a": 4},
			"{\n  \"B\": 3,\n  \"a\": 4,\n  \"｡\": 1,\n  \"\U0001F600\": 2\n}\n"},
	} {
		if got, err := DumpSharedJSON(c.value); err != nil || got != c.want {
			t.Errorf("DumpSharedJSON(%#v) = %q, %v; want %q", c.value, got, err, c.want)
		}
	}
}

// The texts serde_json 1.0.154 (ryu 1.0.23) writes for these floats.
func TestFloatsAreWrittenAsSerdeJSONWritesThem(t *testing.T) {
	t.Parallel()
	tenth, fifth := 0.1, 0.2 // added at run time, not as exact constants
	for _, c := range []struct {
		value float64
		want  string
	}{
		{1, "1.0"},
		{100, "100.0"},
		{12.34, "12.34"},
		{tenth + fifth, "0.30000000000000004"},
		{1e15, "1000000000000000.0"},
		{1234567890123456, "1234567890123456.0"},
		{1e16, "1e16"},
		{12345678901234568, "1.2345678901234568e16"},
		{123456789012345680000, "1.2345678901234568e20"},
		{1e21, "1e21"},
		{1.5e300, "1.5e300"},
		{math.MaxFloat64, "1.7976931348623157e308"},
		{0.000123, "0.000123"},
		{1e-5, "0.00001"},
		{1e-6, "1e-6"},
		{1e-7, "1e-7"},
		{1.5e-7, "1.5e-7"},
		{5e-324, "5e-324"},
		{0, "0.0"},
		{math.Copysign(0, -1), "-0.0"},
		{-2.5, "-2.5"},
		{math.NaN(), "null"},
		{math.Inf(1), "null"},
	} {
		if got := FormatFloat(c.value); got != c.want {
			t.Errorf("FormatFloat(%v) = %q, want %q", c.value, got, c.want)
		}
	}
}

func TestIntegersAndFloatsStayApartThroughReadingAndWriting(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ in, want string }{
		{`1000`, `1000`},
		{`1000.0`, `1000.0`},
		{`1e2`, `100.0`},
		{`1.50`, `1.5`},
		{`-0`, `-0.0`},
		{`-5`, `-5`},
		{`18446744073709551615`, `18446744073709551615`},
		{`18446744073709551616`, `1.8446744073709552e19`},
		{`-9223372036854775808`, `-9223372036854775808`},
		{`-9223372036854775809`, `-9.223372036854776e18`},
		{`{"a":1,"a":2.0}`, `{"a":2.0}`},
		{` {"b":[true,false,null],"a":"x"} `, `{"a":"x","b":[true,false,null]}`},
	} {
		value, err := ParseJSON([]byte(c.in))
		if err != nil {
			t.Errorf("ParseJSON(%s): %v", c.in, err)
			continue
		}
		if got, err := CompactJSON(value); err != nil || got != c.want {
			t.Errorf("%s is written %s, %v; want %s", c.in, got, err, c.want)
		}
	}
	for _, in := range []string{`1e400`, `{"a":1} x`, `[1,]`, ``} {
		if value, err := ParseJSON([]byte(in)); err == nil {
			t.Errorf("ParseJSON(%q) = %v", in, value)
		}
	}
	type record struct {
		Float float64        `json:"float"`
		Int   int64          `json:"int"`
		Raw   jsontext.Value `json:"raw"`
		Any   any            `json:"any"`
	}
	got, err := CompactJSON(record{Float: 1, Int: 1, Raw: jsontext.Value(`{"b":1.50,"a":1}`), Any: 2.0})
	if want := `{"any":2.0,"float":1.0,"int":1,"raw":{"a":1,"b":1.5}}`; err != nil || got != want {
		t.Errorf("a record is written %s, %v; want %s", got, err, want)
	}
}

func TestStringsEscapeOnlyQuotesBackslashesAndControls(t *testing.T) {
	t.Parallel()
	got, err := CompactJSON("\"\\\x00\x1f\b\f\n\r\t\x7f<>&/ é名")
	if want := `"\"\\\u0000\u001f\b\f\n\r\t` + "\x7f<>&/ é名\""; err != nil || got != want {
		t.Errorf("written %s, %v; want %s", got, err, want)
	}
}

func TestDecodingRefusesAMissingOrNullRequiredMember(t *testing.T) {
	t.Parallel()
	type inner struct {
		Name string `json:"name"`
	}
	type embedded struct {
		Kind string `json:"kind"`
	}
	type record struct {
		embedded
		ID       uint64            `json:"id"`
		Note     *string           `json:"note"`
		Tags     []string          `json:"tags,omitzero"`
		Parent   Maybe[string]     `json:"parent,omitzero"`
		Extra    any               `json:"extra"`
		Items    []inner           `json:"items"`
		Children map[string]*inner `json:"children,omitzero"`
	}
	const complete = `"kind":"k","id":1,"extra":null,"items":[{"name":"a"}]`
	for _, c := range []struct{ in, problem string }{
		{`{` + complete + `}`, ""},
		{`{` + complete + `,"note":null,"tags":["x"],"children":{"c":null}}`, ""},
		{`{"kind":"k","extra":1,"items":[]}`, "missing field `id`"},
		{`{"kind":"k","id":null,"extra":1,"items":[]}`, "null, expected a value for field `id`"},
		{`{"id":1,"extra":1,"items":[]}`, "missing field `kind`"},
		{`{"kind":"k","id":1,"items":[]}`, "missing field `extra`"},
		{`{"kind":"k","id":1,"extra":1,"items":[{}]}`, "missing field `items[0].name`"},
		{`{` + complete + `,"children":{"c":{}}}`, "missing field `children.c.name`"},
		// json/v2 reads a null it cannot hold as the zero value; serde
		// refuses it, as the value, an item or a map's value alike.
		{`null`, "null, expected a value"},
		{`{` + complete + `,"tags":["x",null]}`, "null, expected a value at `tags[1]`"},
		{`{"kind":"k","id":1,"extra":1,"items":[null]}`, "null, expected a value at `items[0]`"},
	} {
		var got record
		err := DecodeJSON([]byte(c.in), &got)
		if c.problem == "" && err != nil || c.problem != "" && (err == nil || !strings.Contains(err.Error(), c.problem)) {
			t.Errorf("DecodeJSON(%s) = %v, want %q", c.in, err, c.problem)
		}
	}
	// Types that hold a null still take one, as the value or an item.
	for _, c := range []struct {
		in string
		v  any
	}{
		{`null`, new(*inner)},
		{`null`, new(any)},
		{`[null]`, new([]*inner)},
		{`{"a":null}`, new(map[string]any)},
	} {
		if err := DecodeJSON([]byte(c.in), c.v); err != nil {
			t.Errorf("DecodeJSON(%s) into %T: %v", c.in, c.v, err)
		}
	}
	var names map[string]string
	if err := DecodeJSON([]byte(`{"a":null}`), &names); err == nil {
		t.Error("a null string in a map is read")
	}
}

func TestMaybeTellsAnAbsentMemberFromNullAndAValue(t *testing.T) {
	t.Parallel()
	type patch struct {
		Parent Maybe[string] `json:"parent,omitzero"`
	}
	for _, c := range []struct {
		in   string
		set  bool
		want *string
	}{
		{`{}`, false, nil},
		{`{"parent":null}`, true, nil},
		{`{"parent":"p"}`, true, new("p")},
	} {
		var got patch
		if err := DecodeJSON([]byte(c.in), &got); err != nil {
			t.Fatal(err)
		}
		if got.Parent.Set != c.set || (got.Parent.Value == nil) != (c.want == nil) ||
			c.want != nil && *got.Parent.Value != *c.want {
			t.Errorf("%s reads as %+v", c.in, got.Parent)
		}
		if out, err := json.Marshal(got); err != nil || string(out) != c.in {
			t.Errorf("%s is written back as %s, %v", c.in, out, err)
		}
	}
}
