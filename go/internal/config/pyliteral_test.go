package config

import (
	"reflect"
	"slices"
	"testing"

	"guildbotics/go/internal/base"
)

// readDeclared is the module's metadata as JSON values, or the error.
func readDeclared(t *testing.T, source string) (any, error) {
	t.Helper()
	declared, err := pythonDeclaration(source)
	if err != nil {
		return nil, err
	}
	return declared.Metadata.Plain(), nil
}

func parsedJSON(t *testing.T, text string) any {
	t.Helper()
	value, err := base.ParseJSON([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func TestTheDeclarationIsTheLiteralAssignedAtTheTop(t *testing.T) {
	t.Parallel()
	source := `"""A command.

COMMAND_METADATA = "in the docstring"
"""

import os  # COMMAND_METADATA = "a comment"

COMMAND_METADATA: dict[str, object] = {
    "description": {
        "en": "Inspect " "a ticket.",  # implicit concatenation
        'ja': 'チケット\tを\u78ba認',
    },
    "read_only": True,
    "inspects": ["diagnostics", "config",],
    "numbers": (1, -2, 0x10, 1_000, 2.5e1, None),
}


def main():
    COMMAND_METADATA = {"read_only": False}
`
	declared, err := pythonDeclaration(source)
	if err != nil {
		t.Fatal(err)
	}
	want := parsedJSON(t, `{
		"description": {"en": "Inspect a ticket.", "ja": "チケット\tを確認"},
		"read_only": true,
		"inspects": ["diagnostics", "config"],
		"numbers": [1, -2, 16, 1000, 25.0, null]
	}`)
	if got := declared.Metadata.Plain(); !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v", got)
	}
	if !slices.Equal(declared.Metadata.Keys, []string{"description", "read_only", "inspects", "numbers"}) {
		t.Errorf("keys %q", declared.Metadata.Keys)
	}
	if !slices.Equal(declared.Tuples, []string{"numbers"}) {
		t.Errorf("tuples %q", declared.Tuples)
	}
}

func TestAModuleWithoutOneDeclaresNothing(t *testing.T) {
	t.Parallel()
	for _, source := range []string{
		"",
		"COMMAND_METADATA: dict\n",
		"print(COMMAND_METADATA)\n",
		"COMMAND_METADATA_X = {'a': 1}\n",
		"COMMAND_METADATA == {'a': 1}\n",
		"COMMAND_METADATA = OTHER = {'read_only': True}\n",
	} {
		got, err := readDeclared(t, source)
		if err != nil || !reflect.DeepEqual(got, map[string]any{}) {
			t.Errorf("%q: %#v, %v", source, got, err)
		}
	}
}

func TestWhatIsNotOneReadableLiteralMappingIsRefused(t *testing.T) {
	t.Parallel()
	for _, source := range []string{
		"COMMAND_METADATA = dict(read_only=True)\n",
		"COMMAND_METADATA = {1: True}\n",
		"COMMAND_METADATA = {'a', 'b'}\n",
		"COMMAND_METADATA = {'a': b'x'}\n",
		"COMMAND_METADATA = {'a': f'{x}'}\n",
		"COMMAND_METADATA = {'a': '\\N{BULLET}'}\n",
		"COMMAND_METADATA = {'a': 1j}\n",
		"COMMAND_METADATA = {'a': 1e400}\n",
		"COMMAND_METADATA = ['read_only']\n",
		"COMMAND_METADATA = {'read_only': True} + {}\n",
		"COMMAND_METADATA = {'a': 1}\nCOMMAND_METADATA = {'b': 2}\n",
		"x = 'unterminated\nCOMMAND_METADATA = {'read_only': True}\n",
		"\ufeffCOMMAND_METADATA = {'read_only': True}\n",
	} {
		if got, err := readDeclared(t, source); err != errUnreadable {
			t.Errorf("%q: %#v, %v", source, got, err)
		}
	}
}

func TestStatementsAreFoundAsPythonReadsThem(t *testing.T) {
	t.Parallel()
	readOnly := map[string]any{"read_only": true}
	for _, source := range []string{
		"COMMAND_METADATA = ({'read_only': True})\n",
		"import os; COMMAND_METADATA = {'read_only': True}\n",
		"COMMAND_METADATA = {'read_only': True};\n",
		"COMMAND_METADATA = \\\r\n{'read_only': True}\r\n",
		"X = f\"{d[\"it's\"]}\"\nCOMMAND_METADATA = {'read_only': True}\n",
		"v = f\"{fn(\"(\")}\"\nCOMMAND_METADATA = {'read_only': True}\n",
		"v = f\"{x:>{w}} {{literal}}\"\nCOMMAND_METADATA = {'read_only': True}\n",
		"@decorated\ndef f():\n    pass\n\nCOMMAND_METADATA = {'read_only': True}\n",
		"if __name__ == '__main__':\n    COMMAND_METADATA = {}\nCOMMAND_METADATA = {'read_only': True}\n",
		"n = 1\nv = f\"{n:#06x} {n:'^10} {n!r:>{n}}\"\nCOMMAND_METADATA = {'read_only': True}\n",
		"COMMAND_METADATA: Annotated[dict, F(a=1)] = {'read_only': True}\n",
		"if True: pass; COMMAND_METADATA = {}\nCOMMAND_METADATA = {'read_only': True}\n",
		"class C: x = 1; COMMAND_METADATA = {}\nCOMMAND_METADATA = {'read_only': True}\n",
		"def f():\n    pass\n\f    COMMAND_METADATA = {}\nCOMMAND_METADATA = {'read_only': True}\n",
	} {
		got, err := readDeclared(t, source)
		if err != nil || !reflect.DeepEqual(got, readOnly) {
			t.Errorf("%q: %#v, %v", source, got, err)
		}
	}
	for source, want := range map[string]string{
		"COMMAND_METADATA = {'d': \"\"\"a\r\nb\"\"\", 'k': {1: 'x', None: 'y'}}\r\n": `{"d": "a\nb", "k": {"1": "x", "null": "y"}}`,
		"COMMAND_METADATA = {'a': r'\\d'}\n":                                         `{"a": "\\d"}`,
	} {
		got, err := readDeclared(t, source)
		if err != nil || !reflect.DeepEqual(got, parsedJSON(t, want)) {
			t.Errorf("%q: %#v, %v", source, got, err)
		}
	}
}

func TestMainIsReadWithoutImportingTheCommand(t *testing.T) {
	t.Parallel()
	// The sources of records/golden/screens.json, whose entry test covers
	// these through the command screens.
	for source, want := range map[string]struct{ arguments, description string }{
		"COMMAND_METADATA = {\"inputs\": {\"extra_args\": \"optional\"}}\n\ndef main(context, path, count=2, /, flag=True, *, title=\"x\", other=None):\n    \"\"\"Inspect a file.\n\n    More detail.\n    \"\"\"\n    return path\n": {
			`[{"name": "path", "kind": "positional", "required": true, "default": ""},
			{"name": "count", "kind": "positional", "required": false, "default": "2"},
			{"name": "flag", "kind": "positional", "required": false, "default": "True"},
			{"name": "title", "kind": "keyword", "required": false, "default": "x"},
			{"name": "other", "kind": "keyword", "required": false, "default": ""}]`,
			"Inspect a file.",
		},
		"async def main(ctx, path, *args, title='x', **kwargs):\n    return path\n": {
			`[{"name": "path", "kind": "positional", "required": true, "default": ""},
			{"name": "title", "kind": "keyword", "required": false, "default": "x"}]`,
			"",
		},
	} {
		defined, err := pythonDefinesMain(source)
		if !defined || err != nil {
			t.Errorf("%q: %v, %v", source, defined, err)
		}
		if got := pythonScreenArguments(source); !reflect.DeepEqual(any(got), parsedJSON(t, want.arguments)) {
			t.Errorf("%q: %#v", source, got)
		}
		if got := pythonMainDescription(source); got != want.description {
			t.Errorf("%q: %q", source, got)
		}
	}
	if defined, err := pythonDefinesMain("def helper():\n    pass\n"); defined || err != nil {
		t.Errorf("%v, %v", defined, err)
	}
}
