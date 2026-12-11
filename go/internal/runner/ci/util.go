package ci

import (
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"maps"
	"math"
	"math/bits"
	"reflect"
	"slices"
	"strings"

	"guildbotics/go/internal/base"
)

// message is an error whose text is a sentence shown as it is.
type message string

func (m message) Error() string { return string(m) }

// setVariant sets *v to text when it is one of variants, as serde reads a
// unit variant.
func setVariant[T ~string](v *T, text []byte, variants ...T) error {
	for _, variant := range variants {
		if string(text) == string(variant) {
			*v = variant
			return nil
		}
	}
	names := make([]string, len(variants))
	for i, variant := range variants {
		names[i] = "`" + string(variant) + "`"
	}
	expected := names[0]
	switch {
	case len(names) == 2:
		expected = names[0] + " or " + names[1]
	case len(names) > 2:
		expected = "one of " + strings.Join(names, ", ")
	}
	return fmt.Errorf("unknown variant `%s`, expected %s", text, expected)
}

// decodeValue reads one value into v as base.DecodeJSON does, whatever the
// options of the document around it.
func decodeValue[T any](dec *jsontext.Decoder, v *T) error {
	raw, err := dec.ReadValue()
	if err != nil {
		return err
	}
	return base.DecodeJSON(raw, v)
}

// decodeDenying reads one value into v as base.DecodeJSON does, refusing a
// member that is none of T's fields (Rust's deny_unknown_fields). The
// values inside keep their own rule, whatever the options of the document
// around it.
func decodeDenying[T any](dec *jsontext.Decoder, v *T) error {
	raw, err := dec.ReadValue()
	if err != nil {
		return err
	}
	var members map[string]jsontext.Value
	if json.Unmarshal(raw, &members) == nil {
		fields := jsonNames(reflect.TypeFor[T]())
		for _, name := range slices.Sorted(maps.Keys(members)) {
			if !slices.Contains(fields, name) {
				return fmt.Errorf("unknown field `%s`", name)
			}
		}
	}
	return base.DecodeJSON(raw, v)
}

// jsonNames are the member names of struct t's fields.
func jsonNames(t reflect.Type) []string {
	var names []string
	for field := range t.Fields() {
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if field.IsExported() && name != "-" {
			names = append(names, cmp.Or(name, field.Name))
		}
	}
	return names
}

func saturatingAdd(a, b uint64) uint64 {
	sum, carry := bits.Add64(a, b, 0)
	if carry != 0 {
		return math.MaxUint64
	}
	return sum
}

func saturatingSub(a, b uint64) uint64 {
	if b > a {
		return 0
	}
	return a - b
}

func saturatingMul(a, b uint64) uint64 {
	hi, lo := bits.Mul64(a, b)
	if hi != 0 {
		return math.MaxUint64
	}
	return lo
}

// EncodeSegment percent-encodes every byte of value but ASCII letters and
// digits, for one segment of a URL path.
func EncodeSegment(value string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(value); i++ {
		c := value[i]
		if isASCIIAlphanumeric(c) {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&0xf])
		}
	}
	return b.String()
}
