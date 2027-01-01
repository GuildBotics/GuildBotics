package config

import (
	"path/filepath"
	"slices"
	"testing"
)

func TestASourceIsValidatedAsItsExtensionReadsIt(t *testing.T) {
	t.Parallel()
	for _, c := range [][2]string{
		{".md", "No frontmatter.\n"},
		{".md", "---\n---\nEmpty frontmatter.\n"},
		{".md", "---\nbrain: none\nrequires: [llm, chat_service]\n---\n"},
		{".yml", "commands:\n  - print: done\n  - other arg\n  - command: x\n"},
		{".py", "COMMAND_METADATA = {\"requires\": [\"cli_agent\"]}\n\nasync def main(context):\n    pass\n"},
		{".sh", "this is not checked\x00"},
	} {
		if invalid := ValidateSource(c[0], c[1]); invalid != nil {
			t.Errorf("%q: %s", c[1], invalid.Message)
		}
	}
	for _, c := range [][3]string{
		{".md", "---\n- a\n---\n", "Command frontmatter must be a mapping."},
		{".yaml", "", "Command YAML must define a mapping."},
		{".yaml", "- a\n", "Command YAML root must be a mapping."},
		{".yaml", "inputs: [", "Command YAML is not valid."},
		{".py", "x = 1\n", "Python command must define a top-level 'main' function."},
		{".py", "def main(:\n    '''\n", "Python command has a syntax error: invalid syntax."},
		{".md", "---\ninputs: x\n---\n", "Command 'inputs' must be a mapping."},
		{".md", "---\ninputs:\n  z: 1\n  a: 2\n---\n", "Command 'inputs' has unsupported fields: a, z."},
		{".md", "---\ninputs:\n  message: x\n---\n", "Command 'inputs.message' must be one of: hidden, optional, required."},
		{".md", "---\nargs:\n  bad-name: {}\n---\n", "Invalid command argument name: 'bad-name'."},
		{".md", "---\nargs:\n  a: 1\n---\n", "Command argument 'a' must be a mapping."},
		{".md", "---\nargs:\n  a: {z: 1, y: 2}\n---\n", "Command argument 'a' has unsupported fields: y, z."},
		{".md", "---\nargs:\n  a: {default: [1]}\n---\n", "Command argument 'a' default must be a scalar value."},
		{".md", "---\nargs:\n  a: {required: yes please}\n---\n", "Command argument 'a' required must be true or false."},
		{".md", "---\nargs:\n  a: {required: true, default: x}\n---\n", "Command argument 'a' cannot be required and have a default."},
		{".md", "---\nread_only: maybe\n---\n", "Command 'read_only' must be true or false."},
		{".md", "---\ninspects: [network]\n---\n", "Command 'inspects' must be a list of: diagnostics, config."},
		{".md", "---\nrequires: llm\n---\n", "Command 'requires' must be a list of: llm, cli_agent, code_hosting_service, ticket_service, chat_service."},
		{".yml", "commands:\n  - to_pdf: doc.pdf\n", "Command entry requires 'command', 'path', 'name' or an inline command key (e.g. 'prompt', 'python', 'script', 'print', 'to_html')."},
		{".yml", "commands:\n  - ''\n", "Command entry string cannot be empty."},
		{".yml", "commands:\n  - \"a 'b\"\n", "Command entry could not be parsed: No closing quotation."},
		{".yml", "commands:\n  - 1\n", "Command entry must be a mapping or string."},
		{".md", "---\rinputs: x\r---\r", "Command 'inputs' must be a mapping."},
		{".py", "COMMAND_METADATA = {}\nCOMMAND_METADATA = {}\ndef main(c):\n    pass\n", "Python command must declare COMMAND_METADATA at most once, as a static literal mapping with string keys."},
		{".TOML", "", "Unsupported command extension: '.TOML'."},
	} {
		if invalid := ValidateSource(c[0], c[1]); invalid == nil || invalid.Message != c[2] {
			t.Errorf("%q: %+v", c[1], invalid)
		}
	}
	unsupported := ValidateSource(".toml", "")
	if unsupported.Code != "command_file_unsupported_format" || unsupported.Context["extension"] != ".toml" {
		t.Errorf("%+v", unsupported)
	}
	syntax := ValidateSource(".yaml", "a: 1\nb: [\n")
	if _, line := syntax.Context["line"]; !line {
		t.Errorf("%+v", syntax)
	} else if _, column := syntax.Context["column"]; !column {
		t.Errorf("%+v", syntax)
	}
}

func TestAGeneratedMarkdownCommandNamesItsBrainAndReadsARequiredMessage(t *testing.T) {
	t.Parallel()
	reason := func(content string) any {
		if invalid := ValidateGeneratedSource(".md", content); invalid != nil {
			return invalid.Context["reason"]
		}
		return nil
	}
	for content, want := range map[string]any{
		"Body.\n":                    "generated_brain_not_explicit",
		"---\nbrain: ' '\n---\n":     "generated_brain_invalid",
		"---\nbrain: default\n---\n": nil,
		"---\nbrain: none\ninputs:\n  message: required\n---\nBody.\n":                                          "required_message_not_consumed",
		"---\nbrain: none\ninputs:\n  message: required\ncommands:\n  - print: x\n---\n":                        nil,
		"---\nbrain: none\ntemplate_engine: jinja2\ninputs:\n  message: required\n---\n{{ context.pipe }}\n":    nil,
		"---\nbrain: none\ntemplate_engine: jinja2\ninputs:\n  message: required\n---\n{{ context['pipe'] }}\n": nil,
		// A dotted pipe ends at a word boundary, Unicode letters included.
		"---\nbrain: none\ntemplate_engine: jinja2\ninputs:\n  message: required\n---\n{{ context.pipeé }}\n": "required_message_not_consumed",
	} {
		if got := reason(content); got != want {
			t.Errorf("%q: %v", content, got)
		}
	}
	if invalid := ValidateGeneratedSource(".sh", "x"); invalid != nil {
		t.Error(invalid)
	}
	if ValidateGeneratedSource(".md", "---\ninputs: x\n---\n") == nil {
		t.Error("an invalid source")
	}
}

// The command that posts another one's output needs what that one needs.
func TestAScheduledPostNeedsWhatTheCommandItPostsNeeds(t *testing.T) {
	t.Parallel()
	templates, err := filepath.Abs("../../../guildbotics/templates")
	if err != nil {
		t.Fatal(err)
	}
	roots := CommandRoots{Config: filepath.Join(t.TempDir(), ".guildbotics", "config"), Templates: templates}
	post, err := roots.Resolve("workflows/chat_post_command", "en", "aki")
	if err != nil {
		t.Fatal(err)
	}
	for command, want := range map[string]bool{"workflows/ticket_driven_workflow a": true, "functions/get_os_ui_language": false} {
		needs := roots.Needs(post, "en", "aki", "channel_name=general", "command="+command)
		if got := slices.ContainsFunc(needs, func(need Need) bool { return need.Kind == "cli_agent" }); got != want || len(needs) < 2 {
			t.Errorf("%s: %v", command, needs)
		}
	}
}

func TestSubcommandWordsFollowPythonShlex(t *testing.T) {
	t.Parallel()
	for source, want := range map[string][]string{
		`"sub/my_tool" a`:     {"sub/my_tool", "a"},
		`sub/escaped\ tool a`: {"sub/escaped tool", "a"},
		"#tool a":             {"#tool", "a"},
		`"a\$b" ''`:           {`a\$b`, ""},
		"a\\\nb":              {"a\nb"},
	} {
		if got, ok := commandWords(source); !ok || !slices.Equal(got, want) {
			t.Errorf("%q: %q", source, got)
		}
	}
	for _, source := range []string{"", "  ", "tool 'unfinished", `tool\`} {
		if got, ok := commandWords(source); ok {
			t.Errorf("%q: %q", source, got)
		}
	}
}
