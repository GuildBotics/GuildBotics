package config

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The command screens' reading of commands: the options a member may pick,
// what each needs to run, and whether a source is a valid command, as the
// Python version reads them (app_api/command_catalog.py,
// commands/validation.py). A command declares what it uses beside its brain
// in requires:.

// commandRequirements are what a command may declare it uses, beside the
// isolated environment every command needs.
var commandRequirements = []string{"llm", "cli_agent", "code_hosting_service", "ticket_service", "chat_service"}

// Need is one kind of thing a command needs to run, with the AI CLI tool it
// names ("" for none and for every other kind).
type Need struct{ Kind, Tool string }

// CommandOption is a command a member may pick, without its requirements,
// and what it needs, sorted.
type CommandOption struct {
	Option map[string]any
	Needs  []Need
}

// InvalidSource is why a source is no valid command, as the screens report it.
type InvalidSource struct {
	Code    string
	Message string
	Context map[string]any
}

func (e *InvalidSource) Error() string { return e.Message }

func invalidSource(message string) *InvalidSource {
	return &InvalidSource{Code: "command_file_invalid_source", Message: message, Context: map[string]any{}}
}

// InvalidUTF8 is a source that is no text.
func InvalidUTF8() *InvalidSource {
	return invalidSource("Command source must be valid UTF-8.").with("reason", "invalid_utf8")
}

func (e *InvalidSource) with(key, value string) *InvalidSource {
	e.Context[key] = value
	return e
}

// Options are the commands the member person ("" for none) may pick, by
// name: every name of the member's and the shared commands (and of the
// bundled ones, for routine) that runs a file, and for routine only those
// whose metadata declares routine: true.
func (r CommandRoots) Options(language, person string, routine bool) ([]CommandOption, error) {
	var directories []string
	if person != "" {
		directories = append(directories, under(r.Config, "team/members/"+person+"/commands"))
	}
	directories = append(directories, under(r.Config, "commands"))
	if routine {
		directories = append(directories, under(r.Templates, "commands"))
	}
	names := map[string]bool{}
	for _, directory := range directories {
		if err := r.collectCommandNames(directory, language, names); err != nil {
			return nil, err
		}
	}
	var options []CommandOption
	for _, name := range sortedKeys(names) {
		path, err := r.Resolve(name, language, person)
		if notFound(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		metadata := r.displayMetadata(path, language)
		if declared, _ := metadata.Get("routine"); routine && declared != true {
			continue
		}
		arguments := r.screenArguments(path, metadata, name)
		inputs := inputsOf(metadata)
		eligible := !routine || inputs["message"] != "required" && (inputs["defined_args"] == "hidden" ||
			!slices.ContainsFunc(arguments, func(a any) bool { return a.(map[string]any)["required"] == true }))
		label := defaultLabel(name)
		if value, ok := metadata.Get("name"); ok && truthy(value) {
			label = pythonText(value)
		}
		category := "custom"
		if first, _, nested := strings.Cut(name, "/"); nested {
			switch first {
			case "workflows":
				category = "workflow"
			case "functions":
				category = "function"
			case "examples":
				category = "example"
			}
		}
		source := "workspace"
		if pathWithin(path, r.Templates) {
			source = "template"
		}
		options = append(options, CommandOption{
			Needs: r.Needs(path, language, person),
			Option: map[string]any{"command": name, "label": label, "description": metadataText(metadata, "description"),
				"category": category, "source": source, "path": path, "arguments": arguments, "inputs": inputs,
				"routine_eligible": eligible},
		})
	}
	return options, nil
}

// LineNeeds is what a schedule's or patrol's command line needs.
func (r CommandRoots) LineNeeds(line, language, person string) []Need {
	words, ok := commandWords(line)
	if !ok {
		return nil
	}
	path, err := r.Resolve(words[0], language, person)
	if err != nil {
		return nil
	}
	return r.Needs(path, language, person, words[1:]...)
}

// Needs is what the command at path needs to run for person: the isolated
// environment, what it declares, what its brain runs, and what its
// subcommands need. args are those it is given: the command that posts
// another one's output names that one in them.
func (r CommandRoots) Needs(path, language, person string, args ...string) []Need {
	needs, seen := map[Need]bool{{Kind: "environment"}: true}, map[string]bool{}
	r.collectNeeds(path, language, person, seen, needs)
	if filepath.Base(path) == "chat_post_command.py" {
		for _, arg := range args {
			line, _ := strings.CutPrefix(arg, "command=")
			if words, ok := commandWords(line); ok && line != arg {
				if posted, err := r.Resolve(words[0], language, person); err == nil {
					r.collectNeeds(posted, language, person, seen, needs)
				}
			}
		}
	}
	sorted := make([]Need, 0, len(needs))
	for need := range needs {
		sorted = append(sorted, need)
	}
	slices.SortFunc(sorted, func(a, b Need) int {
		if c := strings.Compare(a.Kind, b.Kind); c != 0 {
			return c
		}
		return strings.Compare(a.Tool, b.Tool)
	})
	return sorted
}

func (r CommandRoots) collectNeeds(path, language, person string, seen map[string]bool, needs map[Need]bool) {
	if path = filepath.Clean(path); seen[path] {
		return
	}
	seen[path] = true
	// A declaration that cannot be read declares nothing, and a Markdown
	// command's brain is then its default.
	declared, err := r.Metadata(path)
	if err != nil {
		declared = emptyDeclaration()
	}
	metadata := declared.Metadata
	if extension, _ := pathExtension(path); extension == "md" {
		brain, found := metadata.Get("brain")
		r.brainNeeds(brain, found, person, needs)
	}
	kinds, _ := declaredRequirements(metadata)
	for _, kind := range kinds {
		needs[Need{Kind: kind}] = true
	}
	parent := filepath.Dir(path)
	for _, entry := range commandEntries(metadata) {
		var reference string
		var referenced bool
		switch e := entry.(type) {
		case string:
			reference, referenced = e, true
		case Mapping:
			_, prompt := e.Get("prompt")
			_, print := e.Get("print")
			switch {
			case prompt || print:
				if !print {
					brain, found := e.Get("brain")
					r.brainNeeds(brain, found, person, needs)
				}
			case slices.ContainsFunc([]string{"python", "script", "to_html"}, func(k string) bool { _, ok := e.Get(k); return ok }):
			default:
				if value, ok := e.Get("command"); ok && value != nil {
					reference, referenced = pythonText(value), true
				} else {
					for _, key := range []string{"path", "name"} {
						if value, ok := e.Get(key); ok && truthy(value) {
							reference, referenced = pythonText(value), true
							break
						}
					}
				}
			}
		}
		if !referenced {
			continue
		}
		words, ok := commandWords(reference)
		if !ok || words[0] == "" {
			continue
		}
		if child, ok := r.reference(parent, words[0], language, person); ok {
			r.collectNeeds(child, language, person, seen, needs)
		}
	}
}

// brainNeeds adds what a brain named brain (the default one when none is
// named) runs: nothing when it is disabled or its mapping cannot be read,
// which the run itself reports.
func (r CommandRoots) brainNeeds(brain any, named bool, person string, needs map[Need]bool) {
	slot := "default"
	if named {
		slot = pythonText(brain)
	}
	slot = strings.TrimSpace(slot)
	if slices.Contains([]string{"none", "-", "null", "disabled"}, lower(slot)) {
		return
	}
	tool, cli, err := BrainTool(r, person, slot)
	switch {
	case err != nil:
	case !cli:
		needs[Need{Kind: "llm"}] = true
	default:
		needs[Need{Kind: "cli_agent", Tool: tool}] = true
	}
}

// reference is the file a subcommand reference beside parent names: a file
// there, or a command by its name. The run refuses a file outside the roots.
func (r CommandRoots) reference(parent, name, language, person string) (string, bool) {
	beside := under(parent, name)
	var candidates []string
	if _, has := pathExtension(name); !has {
		for _, extension := range commandExtensions {
			candidates = append(candidates, beside+extension)
		}
	}
	for _, path := range append(candidates, beside) {
		if found, err := r.isFile(path); err == nil && found {
			return path, true
		}
	}
	path, err := r.Resolve(name, language, person)
	return path, err == nil
}

// commandEntries are the subcommand entries metadata declares under commands.
func commandEntries(metadata Mapping) []any {
	switch entries := metadata.Values["commands"].(type) {
	case nil:
		return nil
	case []any:
		return entries
	default:
		return []any{entries}
	}
}

// declaredRequirements is what metadata declares under requires, or why that
// is no declaration.
func declaredRequirements(metadata Mapping) ([]string, error) {
	invalid := said(fmt.Sprintf("Command 'requires' must be a list of: %s.", strings.Join(commandRequirements, ", ")))
	switch kinds := metadata.Values["requires"].(type) {
	case nil:
		return nil, nil
	case []any:
		var declared []string
		for _, kind := range kinds {
			kind, ok := kind.(string)
			if !ok || !slices.Contains(commandRequirements, kind) {
				return nil, invalid
			}
			declared = append(declared, kind)
		}
		return declared, nil
	}
	return nil, invalid
}

// ValidateSource is whether content is a valid command for a file with
// extension (with its dot), as the Python version's validate_command_source
// decides it. A Python command is read as tokens: a mistake inside a
// statement is reported when it runs.
func ValidateSource(extension, content string) *InvalidSource {
	// As Python splits lines: at \r\n, \r and \n.
	content = strings.ReplaceAll(strings.ReplaceAll(content, "\r\n", "\n"), "\r", "\n")
	lowered := lower(extension)
	switch lowered {
	case ".md":
		front, found := frontmatter(content)
		if !found || strings.TrimSpace(front) == "" {
			return nil
		}
		value, invalid := parsedSource(front, "Command frontmatter is not valid YAML.")
		if invalid != nil {
			return invalid
		}
		metadata, ok := value.(Mapping)
		if value == nil {
			metadata, ok = Mapping{Values: map[string]any{}}, true
		}
		if !ok {
			return invalidSource("Command frontmatter must be a mapping.")
		}
		return checkDeclarations(metadata, true)
	case ".yaml", ".yml":
		value, invalid := parsedSource(content, "Command YAML is not valid.")
		if invalid != nil {
			return invalid
		}
		if value == nil {
			return invalidSource("Command YAML must define a mapping.")
		}
		metadata, ok := value.(Mapping)
		if !ok {
			return invalidSource("Command YAML root must be a mapping.")
		}
		return checkDeclarations(metadata, true)
	case ".py":
		main, err := pythonDefinesMain(content)
		if err != nil {
			return invalidSource("Python command has a syntax error: invalid syntax.")
		}
		if !main {
			return invalidSource("Python command must define a top-level 'main' function.")
		}
		declared, err := pythonDeclaration(content)
		if err != nil {
			return invalidSource("Python command must declare COMMAND_METADATA at most once, as a static literal mapping with string keys.")
		}
		if declared.Metadata.Values == nil {
			declared.Metadata.Values = map[string]any{}
		}
		return checkDeclarations(declared.Metadata, false)
	case ".sh":
		return nil
	}
	return (&InvalidSource{Code: "command_file_unsupported_format",
		Message: fmt.Sprintf("Unsupported command extension: '%s'.", extension), Context: map[string]any{}}).with("extension", lowered)
}

var readsPipe = regexp.MustCompile(`context` + spaceClass + `*(\.` + spaceClass + `*pipe|\[` + spaceClass + `*['"]pipe['"]` + spaceClass + `*\])`)
var wordRune = regexp.MustCompile(`^` + wordClass)

// ValidateGeneratedSource is ValidateSource, and what a command an AI wrote
// must also hold: a Markdown command names its brain, and one that requires
// a message lets something read it.
func ValidateGeneratedSource(extension, content string) *InvalidSource {
	if invalid := ValidateSource(extension, content); invalid != nil {
		return invalid
	}
	if lower(extension) != ".md" {
		return nil
	}
	// The body follows the frontmatter's closing line.
	front, body := "", content
	if start, end, found := frontmatterSpan(content); found {
		front = content[start:end]
		_, body, _ = strings.Cut(content[end:], "\n")
	}
	value, err := parseYAMLOrdered(front)
	if err != nil {
		value = nil
	}
	metadata := mappingOf(value)
	brain, found := metadata.Get("brain")
	if !found {
		return invalidSource("AI-generated Markdown commands must explicitly declare 'brain' as a non-empty string.").
			with("reason", "generated_brain_not_explicit")
	}
	name, ok := brain.(string)
	if !ok || strings.TrimSpace(name) == "" {
		return invalidSource("AI-generated Markdown commands must set 'brain' to a non-empty string.").
			with("reason", "generated_brain_invalid")
	}
	disabled := slices.Contains([]string{"none", "-", "null", "disabled"}, lower(strings.TrimSpace(name)))
	engine, _ := metadata.Get("template_engine")
	pipe := false
	if engine == "jinja2" {
		for _, hit := range readsPipe.FindAllStringSubmatchIndex(body, -1) {
			// A dotted pipe ends at a word boundary.
			if body[hit[2]] != '.' || !wordRune.MatchString(body[hit[1]:]) {
				pipe = true
				break
			}
		}
	}
	inputs, _ := metadata.Get("inputs")
	message, _ := mappingOf(inputs).Get("message")
	commands, _ := metadata.Get("commands")
	if message == "required" && disabled && !truthy(commands) && !pipe {
		return invalidSource("Markdown command declares a required input message, but brain: none does not "+
			"consume it and no child command can do so. Set 'brain: default' to use the configured LLM or add an "+
			"input-consuming child command.").with("reason", "required_message_not_consumed")
	}
	return nil
}

// parsedSource is the YAML text holds, or why it holds none, at the line and
// column YAML stopped.
func parsedSource(text, message string) (any, *InvalidSource) {
	value, err := parseYAMLOrdered(text)
	if err == nil {
		return value, nil
	}
	invalid := invalidSource(message)
	if yamlErr, ok := errors.AsType[*YAMLError](err); ok && yamlErr.Line > 0 {
		invalid.with("line", strconv.Itoa(yamlErr.Line)).with("column", strconv.Itoa(yamlErr.Column))
	}
	return nil, invalid
}

// checkDeclarations is whether the declarations of metadata are valid:
// inputs, arguments, access, requirements and, for a command that may have
// them, the shape of its subcommand entries.
func checkDeclarations(metadata Mapping, withCommands bool) *InvalidSource {
	inputs, _ := metadata.Get("inputs")
	if _, err := inputPolicy(inputs); err != nil {
		return invalidSource(err.Error())
	}
	if _, err := argumentDefinitions(metadata); err != nil {
		return invalidSource(err.Error())
	}
	if _, err := declaredAccess(Declaration{Metadata: metadata}); err != nil {
		return invalidSource(err.Error())
	}
	if _, err := declaredRequirements(metadata); err != nil {
		return invalidSource(err.Error())
	}
	if !withCommands {
		return nil
	}
	inline := []string{"prompt", "python", "script", "print", "to_html", "command", "path", "name"}
	for _, entry := range commandEntries(metadata) {
		switch e := entry.(type) {
		case Mapping:
			if !slices.ContainsFunc(inline, func(k string) bool { _, ok := e.Get(k); return ok }) {
				return invalidSource("Command entry requires 'command', 'path', 'name' or an inline command key " +
					"(e.g. 'prompt', 'python', 'script', 'print', 'to_html').")
			}
		case string:
			if _, ok := commandWords(e); !ok {
				if strings.TrimSpace(e) == "" {
					return invalidSource("Command entry string cannot be empty.")
				}
				return invalidSource("Command entry could not be parsed: No closing quotation.")
			}
		default:
			return invalidSource("Command entry must be a mapping or string.")
		}
	}
	return nil
}
