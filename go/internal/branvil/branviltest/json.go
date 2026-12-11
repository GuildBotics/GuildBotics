package branviltest

import "fmt"

// J is a JSON value with lookups that give the zero value for what is
// missing, so a test compares what it expects.
type J struct{ V any }

// At is a member of an object, or an item of an array by its index.
func (j J) At(keys ...any) J {
	v := j.V
	for _, k := range keys {
		switch k := k.(type) {
		case string:
			m, _ := v.(map[string]any)
			v = m[k]
		case int:
			a, _ := v.([]any)
			if k < 0 || k >= len(a) {
				return J{}
			}
			v = a[k]
		}
	}
	return J{v}
}

// S is the string at keys, "" when it is not one.
func (j J) S(keys ...any) string {
	s, _ := j.At(keys...).V.(string)
	return s
}

// N is the number at keys, 0 when it is not one.
func (j J) N(keys ...any) float64 {
	n, _ := j.At(keys...).V.(float64)
	return n
}

// B is the bool at keys.
func (j J) B(keys ...any) bool {
	b, _ := j.At(keys...).V.(bool)
	return b
}

// Items are the items of the array at keys.
func (j J) Items(keys ...any) []J {
	a, _ := j.At(keys...).V.([]any)
	out := make([]J, len(a))
	for i, v := range a {
		out[i] = J{v}
	}
	return out
}

// Null is whether the value at keys is null or missing.
func (j J) Null(keys ...any) bool { return j.At(keys...).V == nil }

func (j J) String() string { return fmt.Sprint(j.V) }
