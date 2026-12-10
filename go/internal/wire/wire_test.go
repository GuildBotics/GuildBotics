package wire

import (
	"encoding/json/v2"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// What is left out is written as its default, {} and [] included, as Python
// writes it; a uniqueItems array keeps its order.
func TestDefaultsAreWrittenAsPythonWritesThem(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name        string
		into        any
		read, wrote string
	}{
		{"empty list", new(CommandAccess), `{"read_only":true}`, `{"inspects":[],"read_only":true}`},
		{"unique items in order", new(CommandAccess), `{"read_only":false,"inspects":["diagnostics","config"]}`, `{"inspects":["diagnostics","config"],"read_only":false}`},
		{"empty object", new(ResolvedBrain), `{"kind":"ai_cli","slot":"main"}`, `{"definition":{},"kind":"ai_cli","slot":"main"}`},
		{"null and empty text", new(CommandReplyJson), `{}`, `{"failure":null,"result":null,"text_output":""}`},
	} {
		if err := Read([]byte(c.read), c.into); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		data, err := json.Marshal(c.into)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(value(t, data), value(t, []byte(c.wrote))) {
			t.Errorf("%s: written as %s, want %s", c.name, data, c.wrote)
		}
	}
}

// A payload the host passes through keeps its own text: a float that is a
// whole number stays a float, and an integer beyond float64 stays exact.
// A free-form value is kept whole; a free-form object keeps each member's
// value, in the order the writer picks.
func TestPassedThroughPayloadsKeepTheirText(t *testing.T) {
	t.Parallel()
	const payload = `{"x":1.0,"n":12345678901234567890}`
	var reply CommandReplyJson
	if err := Read([]byte(`{"result":`+payload+`,"text_output":"","failure":null}`), &reply); err != nil {
		t.Fatal(err)
	}
	var invocation WorkflowInvocation
	if err := Read([]byte(`{"person_id":"mirabel","command":"c","source":"manual","trigger_type":"generic","payload":`+payload+`}`), &invocation); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		v    any
		want []string
	}{
		{reply, []string{`"result":` + payload}},
		{invocation, []string{`"x":1.0`, `"n":12345678901234567890`}},
	} {
		data, err := json.Marshal(c.v)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range c.want {
			if !strings.Contains(string(data), want) {
				t.Errorf("written as %s, want %s byte for byte", data, want)
			}
		}
	}
}

func TestReadRefusesWhatTheSchemasRefuse(t *testing.T) {
	t.Parallel()
	guest := func(brain string) string {
		return `{"brains":{"main":` + brain + `},"commands":{},"language":"en","member":{},"project":{}}`
	}
	for _, c := range []struct {
		name  string
		into  any
		data  string
		valid bool
	}{
		{"required member present", new(CommandRequestJson), `{"path":"/c/p.py","name":"p","args":[],"cwd":"/w"}`, true},
		{"required member missing", new(CommandRequestJson), `{"name":"p","args":[],"cwd":"/w"}`, false},
		{"enum value", new(CommandAccess), `{"read_only":true,"inspects":["config"]}`, true},
		{"value outside the enum", new(CommandAccess), `{"read_only":true,"inspects":["secrets"]}`, false},
		{"closed root", new(TroubleshootingResultJson), `{"message":"m","trace_ids":["t1"]}`, true},
		{"unknown member of a closed root", new(TroubleshootingResultJson), `{"message":"m","extra":1}`, false},
		{"closed member", new(ResolvedGuestJson), guest(`{"kind":"model","slot":"main"}`), true},
		{"unknown member of a closed member", new(ResolvedGuestJson), guest(`{"kind":"model","slot":"main","extra":1}`), false},
		{"entry without a type", new(Entry), `{"span":null,"tool":"codex","failed":false}`, false},
		{"entry of an unknown type", new(Entry), `{"type":"trace","span":null,"tool":"codex","failed":false}`, false},
		{"nullable value outside the enum", new(Entry), `{"type":"summary","span":null,"slot":"main","tool":"codex","model_specified":true,"status":"failed","error_category":"quota"}`, false},
		{"nullable integer with a fraction", new(Entry), `{"type":"summary","span":null,"slot":"main","tool":"codex","model_specified":true,"status":"failed","error_status_code":429.5}`, false},
		{"nullable text of another type", new(Entry), `{"type":"credential","span":{"span_id":"s","call_id":"c","parent_id":7,"name":"n"},"tool":"codex","failed":false}`, false},
	} {
		err := Read([]byte(c.data), c.into)
		if (err == nil) != c.valid {
			t.Errorf("%s: error %v, want valid %v", c.name, err, c.valid)
		}
	}
}

// An entry is read as the kind its type names, and written back as it was read.
func TestEntryIsTheKindItsTypeNames(t *testing.T) {
	t.Parallel()
	span := `{"span_id":"s2","call_id":"c1","parent_id":"s1","name":"turn"}`
	for _, c := range []struct {
		data string
		kind func(Entry) bool
	}{
		{`{"type":"event","span":` + span + `,"conversation":{"person_id":"mirabel","adapter":"codex","work_kind":"manual","work_identity":"r1"},"generation":1,"event":{"kind":"assistant","name":"answer"}}`, func(e Entry) bool { return e.Event != nil }},
		{`{"type":"io","span":null,"io_type":"llm.request","payload":{"model":"m"}}`, func(e Entry) bool { return e.Io != nil }},
		{`{"type":"summary","span":` + span + `,"slot":"main","tool":"codex","model_specified":true,"status":"failed","error_category":"rate_limit","error_status_code":429,"duration_ms":1.5}`, func(e Entry) bool { return e.Summary != nil }},
		{`{"type":"credential","span":null,"tool":"codex","failed":true}`, func(e Entry) bool { return e.Credential != nil }},
	} {
		var entry, again Entry
		if err := Read([]byte(c.data), &entry); err != nil {
			t.Fatalf("%s: %v", c.data, err)
		}
		if !c.kind(entry) {
			t.Errorf("%s: read as %+v", c.data, entry)
		}
		data, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		if err := Read(data, &again); err != nil || !c.kind(again) {
			t.Errorf("%s: written as %s, read back as %+v (%v)", c.data, data, again, err)
		}
		if !contains(value(t, data), value(t, []byte(c.data))) {
			t.Errorf("%s: written as %s", c.data, data)
		}
	}
	// An entry built here is written with the type of its kind.
	data, err := json.Marshal(Entry{Credential: &CredentialEntry{Tool: "codex"}})
	if err != nil || value(t, data).(map[string]any)["type"] != "credential" {
		t.Errorf("built entry written as %s (%v)", data, err)
	}
}

// contains reports whether got has every member of want, with the same
// value; got may have more members (the defaults written out).
func contains(got, want any) bool {
	wantObject, ok := want.(map[string]any)
	if !ok {
		return reflect.DeepEqual(got, want)
	}
	gotObject, ok := got.(map[string]any)
	if !ok {
		return false
	}
	for key, member := range wantObject {
		if !contains(gotObject[key], member) {
			return false
		}
	}
	return true
}

// The types Read holds closed are the schemas' additionalProperties: false,
// over the roots the types are generated from.
func TestClosedTypesAreTheClosedSchemas(t *testing.T) {
	t.Parallel()
	source, err := os.ReadFile("generate.go")
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, arg := range strings.Fields(string(source)) {
		root, ok := strings.CutSuffix(arg, ".json")
		if !ok {
			continue
		}
		data, err := os.ReadFile(arg)
		if err != nil {
			t.Fatal(err)
		}
		var schema struct {
			AdditionalProperties any                       `json:"additionalProperties"`
			Defs                 map[string]map[string]any `json:"$defs"`
		}
		if err := json.Unmarshal(data, &schema); err != nil {
			t.Fatal(err)
		}
		if schema.AdditionalProperties == false {
			want = append(want, root[strings.LastIndex(root, "/")+1:]+"Json")
		}
		for name, def := range schema.Defs {
			if def["additionalProperties"] == false {
				want = append(want, name)
			}
		}
	}
	var got []string
	for t := range closed {
		got = append(got, t.Name())
	}
	want = slices.Compact(slices.Sorted(slices.Values(want)))
	if slices.Sort(got); !slices.Equal(got, want) {
		t.Errorf("closed types %v, schemas close %v", got, want)
	}
}
