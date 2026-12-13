package base

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// JSON is written as serde_json writes it (without preserve_order): strings
// escape only '"', '\\' and the controls, floats take ryu's shortest form,
// integers and floats stay apart, and objects list their keys in byte order.
//
// A JSON value here is nil (null), bool, string, an integer type, float64,
// jsontext.Value (raw text, written as the value it holds), []any or
// map[string]any. ParseJSON makes non-negative integers uint64, negative ones
// int64, and the rest float64. Other Go values are written as EncodeJSON
// writes them.

// JSONOptions are the json/v2 options that write floats as serde_json does:
// 1.0 stays 1.0, so the integer 1 and the float 1.0 stay different values.
var JSONOptions = json.WithMarshalers(json.MarshalToFunc(func(enc *jsontext.Encoder, f float64) error {
	return enc.WriteValue(jsontext.Value(FormatFloat(f)))
}))

// EncodeJSON is json/v2's Marshal with JSONOptions and opts.
func EncodeJSON(v any, opts ...json.Options) ([]byte, error) {
	return json.Marshal(v, append([]json.Options{JSONOptions}, opts...)...)
}

// FormatFloat is serde_json's text of a float64 (ryu's shortest digits):
// plain from 1e-5 up to 1e16, keeping ".0" on a whole number, and
// exponential ("1e16", "1.5e-7") beyond; null when it is not finite.
func FormatFloat(f float64) string {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return "null"
	}
	sign := ""
	if math.Signbit(f) {
		sign, f = "-", -f
	}
	if f == 0 {
		return sign + "0.0"
	}
	mantissa, exponent, _ := strings.Cut(strconv.FormatFloat(f, 'e', -1, 64), "e")
	digits := strings.Replace(mantissa, ".", "", 1)
	exp, _ := strconv.Atoi(exponent)
	length := len(digits)
	kk := exp + 1 // 10^(kk-1) <= f < 10^kk
	switch {
	case kk >= length && kk <= 16:
		return sign + digits + strings.Repeat("0", kk-length) + ".0"
	case kk > 0 && kk <= 16:
		return sign + digits[:kk] + "." + digits[kk:]
	case kk > -5 && kk <= 0:
		return sign + "0." + strings.Repeat("0", -kk) + digits
	case length == 1:
		return sign + digits + "e" + strconv.Itoa(kk-1)
	}
	return sign + digits[:1] + "." + digits[1:] + "e" + strconv.Itoa(kk-1)
}

// ParseJSON reads one JSON value as serde_json reads a Value: a repeated
// member keeps its last value, and a number is uint64, int64 or float64 by
// its text ("-0" and integers out of range are floats).
func ParseJSON(data []byte) (any, error) {
	dec := jsontext.NewDecoder(bytes.NewReader(data), jsontext.AllowDuplicateNames(true))
	value, err := parseValue(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.ReadToken(); err != io.EOF {
		if err == nil {
			err = errors.New("trailing characters after the JSON value")
		}
		return nil, err
	}
	return value, nil
}

func parseValue(dec *jsontext.Decoder) (any, error) {
	token, err := dec.ReadToken()
	if err != nil {
		return nil, err
	}
	switch token.Kind() {
	case 'n':
		return nil, nil
	case 't', 'f':
		return token.Bool(), nil
	case '"':
		return token.String(), nil
	case '0':
		return parseNumber(token.String())
	case '[':
		items := []any{}
		for dec.PeekKind() != ']' {
			item, err := parseValue(dec)
			if err != nil {
				return nil, err
			}
			items = append(items, item)
		}
		_, err := dec.ReadToken()
		return items, err
	case '{':
		members := map[string]any{}
		for dec.PeekKind() != '}' {
			name, err := dec.ReadToken()
			if err != nil {
				return nil, err
			}
			if members[name.String()], err = parseValue(dec); err != nil {
				return nil, err
			}
		}
		_, err := dec.ReadToken()
		return members, err
	}
	return nil, fmt.Errorf("unexpected JSON token %v", token)
}

func parseNumber(text string) (any, error) {
	if !strings.ContainsAny(text, ".eE") {
		if !strings.HasPrefix(text, "-") {
			if n, err := strconv.ParseUint(text, 10, 64); err == nil {
				return n, nil
			}
		} else if n, err := strconv.ParseInt(text, 10, 64); err == nil && n != 0 {
			return n, nil
		}
	}
	f, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return nil, fmt.Errorf("number out of range: %s: %w", text, strconv.ErrRange)
	}
	return f, nil
}

// CompactJSON is serde_json's to_string of v.
func CompactJSON(v any) (string, error) {
	var b strings.Builder
	err := writeJSON(&b, v, "", false)
	return b.String(), err
}

// PrettyJSON is serde_json's to_string_pretty of v.
func PrettyJSON(v any) (string, error) {
	var b strings.Builder
	err := writeJSON(&b, v, "", true)
	return b.String(), err
}

// DumpSharedJSON is a shared record as every writer writes it: keys
// sorted, indented by two, ending in a newline, so unchanged content stays
// byte for byte the same.
func DumpSharedJSON(record any) (string, error) {
	text, err := PrettyJSON(record)
	return text + "\n", err
}

func writeJSON(b *strings.Builder, v any, indent string, pretty bool) error {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		b.WriteString(strconv.FormatBool(x))
	case string:
		writeJSONString(b, x)
	case int:
		b.WriteString(strconv.FormatInt(int64(x), 10))
	case int8:
		b.WriteString(strconv.FormatInt(int64(x), 10))
	case int16:
		b.WriteString(strconv.FormatInt(int64(x), 10))
	case int32:
		b.WriteString(strconv.FormatInt(int64(x), 10))
	case int64:
		b.WriteString(strconv.FormatInt(x, 10))
	case uint:
		b.WriteString(strconv.FormatUint(uint64(x), 10))
	case uint8:
		b.WriteString(strconv.FormatUint(uint64(x), 10))
	case uint16:
		b.WriteString(strconv.FormatUint(uint64(x), 10))
	case uint32:
		b.WriteString(strconv.FormatUint(uint64(x), 10))
	case uint64:
		b.WriteString(strconv.FormatUint(x, 10))
	case float64:
		b.WriteString(FormatFloat(x))
	case []any:
		if len(x) == 0 {
			b.WriteString("[]")
			return nil
		}
		b.WriteByte('[')
		for n, item := range x {
			separate(b, n, indent, pretty)
			if err := writeJSON(b, item, indent+"  ", pretty); err != nil {
				return err
			}
		}
		closeJSON(b, indent, pretty, ']')
	case map[string]any:
		if len(x) == 0 {
			b.WriteString("{}")
			return nil
		}
		b.WriteByte('{')
		for n, key := range slices.Sorted(maps.Keys(x)) {
			separate(b, n, indent, pretty)
			writeJSONString(b, key)
			b.WriteByte(':')
			if pretty {
				b.WriteByte(' ')
			}
			if err := writeJSON(b, x[key], indent+"  ", pretty); err != nil {
				return err
			}
		}
		closeJSON(b, indent, pretty, '}')
	case jsontext.Value:
		parsed, err := ParseJSON(x)
		if err != nil {
			return err
		}
		return writeJSON(b, parsed, indent, pretty)
	default:
		text, err := EncodeJSON(v)
		if err != nil {
			return err
		}
		return writeJSON(b, jsontext.Value(text), indent, pretty)
	}
	return nil
}

func separate(b *strings.Builder, n int, indent string, pretty bool) {
	if n > 0 {
		b.WriteByte(',')
	}
	if pretty {
		b.WriteString("\n" + indent + "  ")
	}
}

func closeJSON(b *strings.Builder, indent string, pretty bool, closing byte) {
	if pretty {
		b.WriteString("\n" + indent)
	}
	b.WriteByte(closing)
}

func writeJSONString(b *strings.Builder, s string) {
	const hex = "0123456789abcdef"
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if c < 0x20 {
				b.WriteString(`\u00`)
				b.WriteByte(hex[c>>4])
				b.WriteByte(hex[c&0xf])
			} else {
				b.WriteByte(c)
			}
		}
	}
	b.WriteByte('"')
}

// Maybe is Rust's Option<Option<T>>: a member that is absent (Set false),
// null (Set, Value nil), or a value. Tag the field omitzero so an absent one
// stays absent when written.
type Maybe[T any] struct {
	Set   bool
	Value *T
}

// IsZero is whether the member is absent.
func (m Maybe[T]) IsZero() bool { return !m.Set }

// MarshalJSONTo writes null or the value.
func (m Maybe[T]) MarshalJSONTo(enc *jsontext.Encoder) error {
	if m.Value == nil {
		return enc.WriteToken(jsontext.Null)
	}
	return json.MarshalEncode(enc, *m.Value)
}

// UnmarshalJSONFrom reads null or a value: either way the member is Set.
func (m *Maybe[T]) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	m.Set, m.Value = true, nil
	if dec.PeekKind() == 'n' {
		_, err := dec.ReadToken()
		return err
	}
	var value T
	if err := json.UnmarshalDecode(dec, &value); err != nil {
		return err
	}
	m.Value = &value
	return nil
}

func (Maybe[T]) optionalMember() {}

// DecodeJSON is json/v2's Unmarshal that, as serde does, also refuses an
// input missing a member, or holding null for it, where the Go field has no
// way to say so: a field that is not a pointer, an interface, a
// jsontext.Value or a Maybe, and is not tagged omitzero or omitempty. It
// refuses null as the value, an item or a map's value too where the Go type
// cannot hold it, which json/v2 reads as the zero value.
func DecodeJSON(data []byte, v any, opts ...json.Options) error {
	if err := json.Unmarshal(data, v, opts...); err != nil {
		return err
	}
	tree, err := ParseJSON(data)
	if err != nil {
		return err
	}
	return checkRequired(reflect.TypeOf(v).Elem(), tree, "")
}

var (
	jsonValueType   = reflect.TypeFor[jsontext.Value]()
	optionalType    = reflect.TypeFor[interface{ optionalMember() }]()
	unmarshalerFrom = reflect.TypeFor[json.UnmarshalerFrom]()
	unmarshaler     = reflect.TypeFor[json.Unmarshaler]()
)

// nullable types hold a null: pointers, interfaces, jsontext.Value, Maybe,
// and the types that read their own JSON, which decide for themselves.
func nullable(t reflect.Type) bool {
	return t.Kind() == reflect.Pointer || t.Kind() == reflect.Interface || t == jsonValueType ||
		t.Implements(optionalType) || selfDecoding(t)
}

// selfDecoding types read their own JSON, so their insides are theirs.
func selfDecoding(t reflect.Type) bool {
	p := reflect.PointerTo(t)
	return p.Implements(unmarshalerFrom) || p.Implements(unmarshaler) ||
		p.Implements(reflect.TypeFor[interface{ UnmarshalText([]byte) error }]())
}

// checkRequired checks the JSON value read into a t, at the member path at.
func checkRequired(t reflect.Type, value any, at string) error {
	if value == nil && !nullable(t) {
		return fmt.Errorf("invalid type: null, expected a value at `%s`", at)
	}
	for t.Kind() == reflect.Pointer {
		if value == nil {
			return nil
		}
		t = t.Elem()
	}
	if selfDecoding(t) {
		return nil
	}
	switch t.Kind() {
	case reflect.Struct:
		if members, ok := value.(map[string]any); ok {
			return checkFields(t, members, at)
		}
	case reflect.Slice, reflect.Array:
		items, _ := value.([]any)
		for i, item := range items {
			if err := checkRequired(t.Elem(), item, at+"["+strconv.Itoa(i)+"]"); err != nil {
				return err
			}
		}
	case reflect.Map:
		members, _ := value.(map[string]any)
		for key, item := range members {
			if err := checkRequired(t.Elem(), item, at+"."+key); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkFields(t reflect.Type, members map[string]any, at string) error {
	for field := range t.Fields() {
		tag, tagged := field.Tag.Lookup("json")
		name, options, _ := strings.Cut(tag, ",")
		if name == "-" && options == "" {
			continue
		}
		// An embedded struct's fields are the parent's, its type exported or not.
		if field.Anonymous && name == "" || hasOption(options, "embed") {
			inner := field.Type
			if inner.Kind() == reflect.Struct && !selfDecoding(inner) {
				if err := checkFields(inner, members, at); err != nil {
					return err
				}
			}
			continue
		}
		if !field.IsExported() || hasOption(options, "unknown") {
			continue
		}
		if !tagged || name == "" {
			name = field.Name
		} else if strings.HasPrefix(name, "'") {
			name = strings.Trim(name, "'")
		}
		path := strings.TrimPrefix(at+"."+name, ".")
		value, present := members[name]
		optional := field.Type.Kind() == reflect.Pointer || field.Type.Implements(optionalType) ||
			hasOption(options, "omitzero") || hasOption(options, "omitempty")
		switch {
		case !present && !optional:
			return fmt.Errorf("missing field `%s`", path)
		case present && value == nil && !optional && field.Type.Kind() != reflect.Interface && field.Type != jsonValueType:
			return fmt.Errorf("invalid type: null, expected a value for field `%s`", path)
		case present && value != nil:
			if err := checkRequired(field.Type, value, path); err != nil {
				return err
			}
		}
	}
	return nil
}

func hasOption(options, want string) bool {
	return slices.Contains(strings.Split(options, ","), want)
}
