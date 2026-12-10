package wire

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// golden reads the cases of wire/golden/entry.json, which the Python
// version's entry runs too (tests/guildbotics/test_wire_golden.py).
func golden(t *testing.T) []map[string]jsontext.Value {
	t.Helper()
	data, err := os.ReadFile("../../../wire/golden/entry.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []map[string]jsontext.Value
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	return cases
}

// value is data as a plain JSON value, for comparing by value.
func value(t *testing.T, data []byte) any {
	t.Helper()
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestRequestsAreWrittenAsTheEntryReadsThem(t *testing.T) {
	t.Parallel()
	for _, c := range golden(t) {
		var request CommandRequestJson
		if err := Read(c["request"], &request); err != nil {
			t.Fatalf("%s: %v", c["id"], err)
		}
		data, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		written := value(t, data).(map[string]any)
		for key, want := range value(t, c["request"]).(map[string]any) {
			if !reflect.DeepEqual(written[key], want) {
				t.Errorf("%s: %s written as %v, want %v", c["id"], key, written[key], want)
			}
		}
		// What the case leaves out is written as the entry's defaults.
		if pipe, ok := written["pipe"]; !ok || pipe != "" {
			t.Errorf("%s: pipe written as %v", c["id"], pipe)
		}
		if invocation, ok := written["invocation"]; !ok || invocation != nil {
			t.Errorf("%s: invocation written as %v", c["id"], invocation)
		}
	}
}

func TestTheReplyIsTheOneLineTheEntryWritesOnStdout(t *testing.T) {
	t.Parallel()
	for _, c := range golden(t) {
		var stdout string
		if err := json.Unmarshal(c["stdout"], &stdout); err != nil {
			t.Fatal(err)
		}
		line, rest, found := strings.Cut(stdout, "\n")
		if !found || rest != "" {
			t.Errorf("%s: %q is not one line ending in a newline", c["id"], stdout)
		}
		var reply, want CommandReplyJson
		if err := Read([]byte(line), &reply); err != nil {
			t.Fatalf("%s: %v", c["id"], err)
		}
		if err := Read(c["reply"], &want); err != nil {
			t.Fatalf("%s: %v", c["id"], err)
		}
		// By value: the result keeps its own text, which the case indents.
		got, err := json.Marshal(reply)
		if err != nil {
			t.Fatal(err)
		}
		expected, err := json.Marshal(want)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(value(t, got), value(t, expected)) {
			t.Errorf("%s: reply %s, want %s", c["id"], got, expected)
		}
	}
}

// facts are the facts as the Python version writes them (CommandFacts.dump()).
const facts = `{"person_id":"mirabel","run_id":"r1","work_kind":"manual","work_identity":"r1","trace_id":"t1","access":{"read_only":true,"inspects":["config"]},"inspected":{"config":"/w/.guildbotics/config"},"mounts":{"/tmp":true,"/opt/guildbotics/code/guildbotics":false}}`

func TestTheFactsAreWrittenAsTheEnvironmentReadsThem(t *testing.T) {
	t.Parallel()
	var f CommandFactsJson
	if err := Read([]byte(facts), &f); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.Access.Inspects, []CommandAccessInspectsElem{CommandAccessInspectsElemConfig}) {
		t.Errorf("inspects read as %v", f.Access.Inspects)
	}
	if writable, ok := f.Mounts["/opt/guildbotics/code/guildbotics"]; !ok || writable {
		t.Errorf("code mount read as writable %v, present %v", writable, ok)
	}
	data, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(value(t, data), value(t, []byte(facts))) {
		t.Errorf("written as %s", data)
	}
}
