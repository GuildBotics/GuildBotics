package wire

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
)

// member is a member of a struct type, by its JSON name.
type member struct {
	parent reflect.Type
	name   string
}

// Read reads data into v, a pointer to a wire type, and refuses what its
// schema refuses: a missing required member, a value outside an enum, and a
// member a closed schema does not name.
func Read(data []byte, v any) error {
	if err := json.Unmarshal(data, v); err != nil {
		return err
	}
	return checkClosed(data, reflect.TypeOf(v).Elem(), false)
}

// checkClosed walks data as t and fails on the first member a closed type
// does not name; closedHere says the member being read reads t closed.
// Shapes that do not fit t were already refused by decoding.
func checkClosed(data jsontext.Value, t reflect.Type, closedHere bool) error {
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Map:
		inner := []jsontext.Value{data}
		if t.Kind() == reflect.Slice && json.Unmarshal(data, &inner) != nil {
			return nil
		}
		if t.Kind() == reflect.Map {
			var members map[string]jsontext.Value
			if json.Unmarshal(data, &members) != nil {
				return nil
			}
			// A closed schema that is a map names no members at all.
			if (closed[t] || closedHere) && len(members) > 0 {
				return fmt.Errorf("unknown member %q in %s: %w", slices.Sorted(maps.Keys(members))[0], t.Name(), json.ErrUnknownName)
			}
			inner = slices.Collect(maps.Values(members))
		}
		for _, item := range inner {
			if err := checkClosed(item, t.Elem(), closedHere); err != nil {
				return err
			}
		}
	case reflect.Struct:
		var members map[string]jsontext.Value
		if json.Unmarshal(data, &members) != nil {
			return nil
		}
		for field := range t.Fields() {
			name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			if value, ok := members[name]; ok {
				if err := checkClosed(value, field.Type, closedAt[member{t, name}]); err != nil {
					return err
				}
				delete(members, name)
			}
		}
		if (closed[t] || closedHere) && len(members) > 0 {
			unknown := slices.Sorted(maps.Keys(members))
			return fmt.Errorf("unknown member %q in %s: %w", unknown[0], t.Name(), json.ErrUnknownName)
		}
	}
	return nil
}
