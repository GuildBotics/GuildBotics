package store

import (
	"encoding/binary"
	"unicode/utf8"
)

// Key is an order-preserving composite key. Strings are escaped (00 → 00 FF)
// and end in 00 01, integers are 8 bytes big-endian, so the order of the
// elements is the order of the bytes and no two element lists share bytes.
type Key []byte

// S appends a string element.
func (k Key) S(value string) Key {
	for i := 0; i < len(value); i++ {
		k = append(k, value[i])
		if value[i] == 0 {
			k = append(k, 0xff)
		}
	}
	return append(k, 0, 1)
}

// U appends an integer element.
func (k Key) U(value uint64) Key {
	return binary.BigEndian.AppendUint64(k, value)
}

// KeyPart is one decoded element: a string, or an integer.
type KeyPart struct {
	Str    string
	Num    uint64
	String bool
}

// DecodeKey decodes a key made of the element kinds given ('s' a string, 'u'
// an integer), or reports that raw is not one.
func DecodeKey(raw []byte, kinds string) ([]KeyPart, bool) {
	parts := make([]KeyPart, 0, len(kinds))
	for _, kind := range kinds {
		switch kind {
		case 's':
			var out []byte
			for {
				if len(raw) == 0 {
					return nil, false
				}
				b := raw[0]
				raw = raw[1:]
				if b != 0 {
					out = append(out, b)
					continue
				}
				if len(raw) == 0 {
					return nil, false
				}
				next := raw[0]
				raw = raw[1:]
				if next == 1 {
					break
				}
				if next != 0xff {
					return nil, false
				}
				out = append(out, 0)
			}
			if !utf8.Valid(out) {
				return nil, false
			}
			parts = append(parts, KeyPart{Str: string(out), String: true})
		case 'u':
			if len(raw) < 8 {
				return nil, false
			}
			parts = append(parts, KeyPart{Num: binary.BigEndian.Uint64(raw[:8])})
			raw = raw[8:]
		default:
			return nil, false
		}
	}
	if len(raw) != 0 {
		return nil, false
	}
	return parts, true
}

// PrefixEnd is the smallest byte string greater than every string starting
// with prefix, or nil when there is none.
func PrefixEnd(prefix []byte) []byte {
	end := append([]byte(nil), prefix...)
	for len(end) > 0 {
		last := end[len(end)-1]
		end = end[:len(end)-1]
		if last < 0xff {
			return append(end, last+1)
		}
	}
	return nil
}
