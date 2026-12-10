package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"reflect"
	"testing"

	"guildbotics/go/internal/base"
)

func TestPyYAMLGolden(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("../../../records/golden/yaml.json")
	if err != nil {
		t.Fatal(err)
	}
	fixture, err := base.ParseJSON(data)
	if err != nil {
		t.Fatal(err)
	}
	cases := fixture.([]any)
	if len(cases) != 320 {
		t.Fatalf("%d cases", len(cases))
	}
	for _, c := range cases {
		source, expected := c.(map[string]any)["source"].(string), c.(map[string]any)["expected"]
		got, err := ParseYAML(source)
		if err != nil || !reflect.DeepEqual(got, expected) {
			t.Errorf("%q: got %#v, %v; want %#v", source, got, err, expected)
		}
	}
}

func TestUnsupportedJSONScalars(t *testing.T) {
	t.Parallel()
	// Null keys remain unsupported; non-finite numbers are never JSON values.
	for _, source := range []string{"~: a", "null: a", "v: .inf", "v: .nan", "v: 1.5e+400", ".inf: a"} {
		_, err := ParseYAML(source)
		if yamlErr, ok := errors.AsType[*YAMLError](err); !ok || yamlErr.Line != 0 {
			t.Errorf("%q: %v", source, err)
		}
	}
}

func TestYAMLSyntaxErrorsHaveLineAndColumn(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		source       string
		line, column int
	}{
		{"a: 1\nb: [\n", 3, 1},
		{"args: [\n", 2, 1},
		{"a:\n  - b\n c: d\n", 3, 2},
	} {
		_, err := ParseYAML(c.source)
		yamlErr, ok := errors.AsType[*YAMLError](err)
		if !ok || yamlErr.Line != c.line || yamlErr.Column != c.column {
			t.Errorf("%q: %#v", c.source, err)
		}
	}
}

func TestMappingsKeepDocumentOrder(t *testing.T) {
	t.Parallel()
	value, err := parseYAMLOrdered("z: 1\nname: {fr: a, de: b}\nb: 2\nz: 3\n")
	if err != nil {
		t.Fatal(err)
	}
	m := value.(Mapping)
	name, _ := m.Get("name")
	if got := fmt.Sprint(m.Keys, name.(Mapping).Keys, m.Values["z"]); got != "[z name b] [fr de] 3" {
		t.Error(got)
	}
}

func TestFileErrorKeepsReasonSourceAndInnermostPath(t *testing.T) {
	t.Parallel()
	err := WrapFile("member.yml", fmt.Errorf("cannot read configuration: %w", fs.ErrPermission))
	err = WrapFile("outer.yml", err)
	file, ok := errors.AsType[*FileError](err)
	if !ok || file.Path != "member.yml" || file.Err.Error() != "cannot read configuration: permission denied" {
		t.Fatalf("%#v", err)
	}
	if err.Error() != "member.yml: cannot read configuration: permission denied" {
		t.Error(err)
	}
	if !errors.Is(err, fs.ErrPermission) {
		t.Error("the cause is lost")
	}
}
