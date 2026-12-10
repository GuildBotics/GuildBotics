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

// closed are the types whose schema refuses members it does not name
// (additionalProperties: false). The generator reads every type as open.
var closed = map[reflect.Type]bool{
	reflect.TypeFor[ResolvedGuestJson]():         true,
	reflect.TypeFor[ResolvedBrain]():             true,
	reflect.TypeFor[TroubleshootingResultJson](): true,
}

// Read reads data into v, a pointer to a wire type, and refuses what its
// schema refuses: a missing required member, a value outside an enum, and a
// member a closed schema does not name.
func Read(data []byte, v any) error {
	if err := json.Unmarshal(data, v); err != nil {
		return err
	}
	return checkClosed(data, reflect.TypeOf(v).Elem())
}

// checkClosed walks data as t and fails on the first member a closed type
// does not name. Shapes that do not fit t were already refused by decoding.
func checkClosed(data jsontext.Value, t reflect.Type) error {
	switch t.Kind() {
	case reflect.Pointer:
		return checkClosed(data, t.Elem())
	case reflect.Slice:
		var items []jsontext.Value
		if json.Unmarshal(data, &items) != nil {
			return nil
		}
		for _, item := range items {
			if err := checkClosed(item, t.Elem()); err != nil {
				return err
			}
		}
	case reflect.Map:
		var members map[string]jsontext.Value
		if json.Unmarshal(data, &members) != nil {
			return nil
		}
		for _, member := range members {
			if err := checkClosed(member, t.Elem()); err != nil {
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
			if member, ok := members[name]; ok {
				if err := checkClosed(member, field.Type); err != nil {
					return err
				}
				delete(members, name)
			}
		}
		if closed[t] && len(members) > 0 {
			unknown := slices.Sorted(maps.Keys(members))
			return fmt.Errorf("unknown member %q in %s", unknown[0], t.Name())
		}
	}
	return nil
}
