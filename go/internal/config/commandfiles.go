package config

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"

	"guildbotics/go/internal/base"
)

// The shared command files the screens may select, found with the runtime
// resolver, and the command metadata the screens show.

// CommandFileRevision is the revision of a command file's bytes: their
// SHA-256, in hex.
func CommandFileRevision(data []byte) string {
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

var fileIDEncoding = base64.RawURLEncoding.Strict()

// CommandFileID is the opaque ID of the shared file at relative.
func CommandFileID(relative string) string { return fileIDEncoding.EncodeToString([]byte(relative)) }

// logicalName is the command name the file at relative (under a commands
// directory) runs as in language: without its extension and its locale,
// none when its locale is neither language nor English.
func logicalName(relative, language string) (string, bool) {
	relative = filepath.ToSlash(relative)
	stemmed := relative
	if _, has := pathExtension(relative); has {
		stemmed = relative[:strings.LastIndexByte(relative, '.')]
	}
	name, ok := pathFileName(stemmed)
	if !ok {
		return "", false
	}
	dot := strings.LastIndexByte(name, '.')
	if dot < 0 {
		return stemmed, true
	}
	if locale := name[dot+1:]; locale != language && locale != "en" {
		return "", false
	}
	return withFileName(stemmed, name[:dot]), true
}

// withFileName is path with its last name replaced, as Rust's
// PathBuf::set_file_name replaces it.
func withFileName(path, name string) string {
	parent := path[:strings.LastIndexByte(path, '/')+1]
	if name == "" && parent == "" {
		return ""
	}
	return parent + name
}

// withinRoot is whether path is under root once both are resolved.
func withinRoot(path, root string) bool {
	path, err := base.Canonicalize(path)
	if err != nil {
		return false
	}
	root, err = base.Canonicalize(root)
	return err == nil && pathWithin(path, root)
}

// pathWithin is whether path is root or under it, by names.
func pathWithin(path, root string) bool {
	if path == root {
		return true
	}
	if !strings.HasSuffix(root, string(filepath.Separator)) {
		root += string(filepath.Separator)
	}
	return strings.HasPrefix(path, root)
}

func (r CommandRoots) shared() string { return under(r.Config, "commands") }

// inside is whether path, which need not exist yet, is still in the root it
// is spelled under once links are resolved. Commands are neither listed, read
// nor changed anywhere else.
func (r CommandRoots) inside(path string) (bool, error) {
	root := r.Config
	if pathWithin(path, r.Templates) {
		root = r.Templates
	}
	resolved, err := base.ResolvedPath(path)
	if err != nil {
		return false, err
	}
	root, err = base.ResolvedPath(root)
	return err == nil && pathWithin(resolved, root), err
}

// readable is whether path names something in its root.
func (r CommandRoots) readable(path string) bool {
	if !exists(path) {
		return false
	}
	inside, err := r.inside(path)
	return err == nil && inside
}

// holds is whether path, spelled plainly, is a file the screens may read and
// change: the shared commands are in the configuration, and hold both the
// name, which a change replaces or removes, and what it leads to.
func (r CommandRoots) holds(path string) bool {
	root := r.shared()
	inside, err := r.inside(root)
	return err == nil && inside && path == filepath.Clean(path) &&
		withinRoot(filepath.Dir(path), root) && withinRoot(path, root)
}

// SharedFiles are the effective shared command files in language.
func (r CommandRoots) SharedFiles(language string) (map[string]any, error) {
	files := []any{}
	if inside, err := r.inside(r.shared()); err != nil {
		return nil, err
	} else if !inside {
		return map[string]any{"files": files}, nil
	}
	root := r.shared()
	names := map[string]bool{}
	if err := collectCommandNames(root, root, language, names); err != nil {
		return nil, err
	}
	for _, name := range sortedKeys(names) {
		path, err := r.Resolve(name, language, "")
		if err != nil || !r.holds(path) {
			continue
		}
		summary, err := r.fileSummary(path, name, language)
		if err != nil {
			return nil, err
		}
		files = append(files, summary)
	}
	return map[string]any{"files": files}, nil
}

// SelectedFile is the shared file id names, only while it is still the
// effective shared command of its name.
func (r CommandRoots) SelectedFile(id, language string) (string, bool) {
	if strings.ContainsAny(id, "\r\n") {
		return "", false
	}
	data, err := fileIDEncoding.DecodeString(strings.TrimRight(id, "="))
	if err != nil || !utf8.Valid(data) {
		return "", false
	}
	relative := string(data)
	if filepath.IsAbs(relative) || strings.HasPrefix(relative, "/") || !isCommandFile(relative) {
		return "", false
	}
	path := under(r.shared(), relative)
	if !r.holds(path) || !isFile(path) {
		return "", false
	}
	name, ok := logicalName(relative, language)
	if !ok {
		return "", false
	}
	resolved, err := r.Resolve(name, language, "")
	if err != nil {
		return "", false
	}
	real, err := base.Canonicalize(resolved)
	if err != nil {
		return "", false
	}
	if selected, err := base.Canonicalize(path); err != nil || selected != real {
		return "", false
	}
	return path, true
}

// SharedCommand is the name the shared file path runs as, "" for none.
func (r CommandRoots) SharedCommand(path, language string) string {
	relative, err := relativeTo(path, r.shared())
	if err != nil {
		return ""
	}
	name, _ := logicalName(relative, language)
	return name
}

// relativeTo is path's names under root, with '/'.
func relativeTo(path, root string) (string, error) {
	if !pathWithin(path, root) {
		return "", fmt.Errorf("%s is not under %s", path, root)
	}
	return filepath.ToSlash(strings.TrimPrefix(strings.TrimPrefix(path, root), string(filepath.Separator))), nil
}

func (r CommandRoots) fileSummary(path, name, language string) (map[string]any, error) {
	metadata := displayMetadata(path, language)
	relative, err := relativeTo(path, r.shared())
	if err != nil {
		return nil, err
	}
	label := defaultLabel(name)
	if value, ok := metadata.Get("name"); ok && truthy(value) {
		label = pythonText(value)
	}
	format := "yaml"
	switch extension, _ := pathExtension(path); extension {
	case "md":
		format = "markdown"
	case "py":
		format = "python"
	case "sh":
		format = "shell"
	}
	return map[string]any{"id": CommandFileID(relative), "command": name, "label": label,
		"description": metadataText(metadata, "description"), "relative_path": relative, "format": format}, nil
}

// metadataText is the text of metadata's key, "" without one.
func metadataText(metadata Mapping, key string) string {
	if value, ok := metadata.Get(key); ok {
		return pythonText(value)
	}
	return ""
}

// FileDetail is the shared file at path as its editor shows it.
func (r CommandRoots) FileDetail(path, language string) (map[string]any, error) {
	relative, err := relativeTo(path, r.shared())
	if err != nil {
		return nil, err
	}
	name, _ := logicalName(relative, language)
	result, err := r.fileSummary(path, name, language)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	metadata := displayMetadata(path, language)
	result["content"] = base.UTF8Lossy(data)
	result["revision"] = CommandFileRevision(data)
	result["arguments"] = screenArguments(path, metadata, name)
	result["inputs"] = inputsOf(metadata)
	return result, nil
}

// screenArguments are the arguments a caller may give the command at path,
// as the screens show them: none when its declaration is invalid.
func screenArguments(path string, metadata Mapping, name string) []any {
	if extension, _ := pathExtension(path); extension == "py" {
		data, _ := os.ReadFile(path)
		return pythonScreenArguments(base.UTF8Lossy(data))
	}
	if args, ok := commandArguments(metadata, name); ok {
		return args
	}
	return []any{}
}

// collectCommandNames adds the names of the command files under directory,
// a directory under root, in language. A link to a directory is not entered,
// and a file outside root is not counted.
func collectCommandNames(root, directory, language string, names map[string]bool) error {
	entries, err := os.ReadDir(directory)
	if os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	for _, entry := range entries {
		path := filepath.Join(directory, entry.Name())
		if entry.IsDir() {
			if err := collectCommandNames(root, path, language, names); err != nil {
				return err
			}
			continue
		}
		if !isCommandFile(path) || !withinRoot(path, root) || !isFile(path) {
			continue
		}
		relative, err := relativeTo(path, root)
		if err != nil {
			return err
		}
		if name, ok := logicalName(relative, language); ok {
			names[name] = true
		}
	}
	return nil
}

// displayMetadata is the metadata the screens show of the command at path:
// a Markdown command's body, a Python command's description, and name and
// description in language.
func displayMetadata(path, language string) Mapping {
	declared, err := CommandMetadata(path)
	if err != nil {
		declared = emptyDeclaration()
	}
	metadata := Mapping{Values: map[string]any{}}
	for _, key := range declared.Metadata.Keys {
		metadata.set(key, declared.Metadata.Values[key])
	}
	extension, _ := pathExtension(path)
	if data, err := os.ReadFile(path); err == nil && utf8.Valid(data) {
		source := string(data)
		if extension == "md" {
			body := source
			if _, found := frontmatter(source); found {
				if i := strings.Index(source[4:], "\n---"); i >= 0 {
					body = source[4+i+4:]
				}
			}
			metadata.set("body", strings.TrimLeft(body, "\n"))
		} else if _, found := metadata.Get("description"); extension == "py" && !found {
			metadata.set("description", pythonMainDescription(source))
		}
	}
	for _, key := range []string{"name", "description"} {
		choices, ok := metadata.Values[key].(Mapping)
		if !ok {
			continue
		}
		selected, found := choices.Get(language)
		if !found {
			selected, found = choices.Get("en")
		}
		if !found && len(choices.Keys) > 0 {
			selected, found = choices.Values[choices.Keys[0]], true
		}
		metadata.remove(key)
		if found {
			metadata.set(key, selected)
		}
	}
	return metadata
}

// remove takes key out of m.
func (m *Mapping) remove(key string) {
	if _, ok := m.Values[key]; ok {
		delete(m.Values, key)
		m.Keys = slices.DeleteFunc(m.Keys, func(k string) bool { return k == key })
	}
}

// pythonText is value as the Python version formats it into text: a string
// as it is, True, False and None, and anything else as compact JSON.
func pythonText(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case bool:
		if v {
			return "True"
		}
		return "False"
	case nil:
		return "None"
	}
	var b strings.Builder
	writeOrderedJSON(&b, value)
	return b.String()
}

// writeOrderedJSON writes value as compact JSON, a Mapping's keys in its
// order.
func writeOrderedJSON(b *strings.Builder, value any) {
	switch v := value.(type) {
	case Mapping:
		b.WriteByte('{')
		for i, key := range v.Keys {
			if i > 0 {
				b.WriteByte(',')
			}
			writeOrderedJSON(b, key)
			b.WriteByte(':')
			writeOrderedJSON(b, v.Values[key])
		}
		b.WriteByte('}')
	case []any:
		b.WriteByte('[')
		for i, item := range v {
			if i > 0 {
				b.WriteByte(',')
			}
			writeOrderedJSON(b, item)
		}
		b.WriteByte(']')
	default:
		text, err := base.CompactJSON(v)
		if err != nil {
			panic(err)
		}
		b.WriteString(text)
	}
}

// inputsOf is the command's input policy; the defaults when its declaration
// is invalid.
func inputsOf(metadata Mapping) map[string]any {
	value, _ := metadata.Get("inputs")
	policy, err := inputPolicy(value)
	if err != nil {
		return defaultInputs()
	}
	return policy
}

func defaultInputs() map[string]any {
	return map[string]any{"defined_args": "auto", "extra_args": "hidden", "message": "optional"}
}

var inputFields = []struct {
	name    string
	allowed []string
}{
	{"defined_args", []string{"auto", "hidden"}},
	{"extra_args", []string{"hidden", "optional"}},
	{"message", []string{"hidden", "optional", "required"}},
}

// said is an error in the words the Python version says it in.
type said string

func (e said) Error() string { return string(e) }

// inputPolicy is the input policy value declares, or why it is no valid one.
func inputPolicy(value any) (map[string]any, error) {
	result := defaultInputs()
	if value == nil {
		return result, nil
	}
	raw, ok := value.(Mapping)
	if !ok {
		return nil, said("Command 'inputs' must be a mapping.")
	}
	var unknown []string
	for _, key := range raw.Keys {
		if !slices.ContainsFunc(inputFields, func(f struct {
			name    string
			allowed []string
		}) bool {
			return f.name == key
		}) {
			unknown = append(unknown, key)
		}
	}
	if len(unknown) > 0 {
		slices.Sort(unknown)
		return nil, said(fmt.Sprintf("Command 'inputs' has unsupported fields: %s.", strings.Join(unknown, ", ")))
	}
	for _, field := range inputFields {
		value, found := raw.Get(field.name)
		if !found {
			continue
		}
		if text, ok := value.(string); !ok || !slices.Contains(field.allowed, text) {
			return nil, said(fmt.Sprintf("Command 'inputs.%s' must be one of: %s.", field.name, strings.Join(field.allowed, ", ")))
		}
		result[field.name] = value
	}
	return result, nil
}

// argumentDefinition is an argument a command declares under args.
type argumentDefinition struct {
	name       string
	required   bool
	hasDefault bool
	defaultsTo string
}

// Rust's regex classes, which are Unicode: \w, \d and \s.
var (
	wordClass  = `[\p{L}\p{Nl}\p{M}\p{Nd}\p{Pc}` + runeClass(unicode.Other_Alphabetic, unicode.Join_Control) + `]`
	digitClass = `\p{Nd}`
	spaceClass = `[` + runeClass(unicode.White_Space) + `]`

	argumentName = regexp.MustCompile(`^(?:[A-Za-z_]` + wordClass + `*|` + digitClass + `+)$`)
	placeholders = []*regexp.Regexp{
		regexp.MustCompile(`\$\{` + spaceClass + `*([A-Za-z_]` + wordClass + `*|` + digitClass + `+)` + spaceClass + `*\}`),
		regexp.MustCompile(`\{\{` + spaceClass + `*([A-Za-z_]` + wordClass + `*)` + spaceClass + `*\}\}`),
		regexp.MustCompile(`\{([A-Za-z_]` + wordClass + `*)\}`),
	}
)

// runeClass is the runes of tables, as the ranges of a regexp class.
func runeClass(tables ...*unicode.RangeTable) string {
	var b strings.Builder
	add := func(lo, hi, stride uint32) {
		if stride == 1 {
			fmt.Fprintf(&b, `\x{%x}-\x{%x}`, lo, hi)
			return
		}
		for c := lo; c <= hi; c += stride {
			fmt.Fprintf(&b, `\x{%x}`, c)
		}
	}
	for _, table := range tables {
		for _, r := range table.R16 {
			add(uint32(r.Lo), uint32(r.Hi), uint32(r.Stride))
		}
		for _, r := range table.R32 {
			add(r.Lo, r.Hi, r.Stride)
		}
	}
	return b.String()
}

// argumentDefinitions are the arguments metadata declares under args, in
// document order, or why they are no valid declaration.
func argumentDefinitions(metadata Mapping) ([]argumentDefinition, error) {
	value, _ := metadata.Get("args")
	if value == nil {
		return nil, nil
	}
	raw, ok := value.(Mapping)
	if !ok {
		return nil, said("Command 'args' must be a mapping.")
	}
	var definitions []argumentDefinition
	for _, name := range raw.Keys {
		if !argumentName.MatchString(name) {
			return nil, said(fmt.Sprintf("Invalid command argument name: '%s'.", name))
		}
		definition, ok := raw.Values[name].(Mapping)
		if !ok {
			return nil, said(fmt.Sprintf("Command argument '%s' must be a mapping.", name))
		}
		var unknown []string
		for _, key := range definition.Keys {
			if key != "default" && key != "required" {
				unknown = append(unknown, key)
			}
		}
		if len(unknown) > 0 {
			slices.Sort(unknown)
			return nil, said(fmt.Sprintf("Command argument '%s' has unsupported fields: %s.", name, strings.Join(unknown, ", ")))
		}
		defaultValue, hasDefault := definition.Get("default")
		switch defaultValue.(type) {
		case nil, []any, Mapping:
			if hasDefault {
				return nil, said(fmt.Sprintf("Command argument '%s' default must be a scalar value.", name))
			}
		}
		required := !hasDefault
		if value, found := definition.Get("required"); found {
			if required, ok = value.(bool); !ok {
				return nil, said(fmt.Sprintf("Command argument '%s' required must be true or false.", name))
			}
		}
		if required && hasDefault {
			return nil, said(fmt.Sprintf("Command argument '%s' cannot be required and have a default.", name))
		}
		argument := argumentDefinition{name: name, required: required, hasDefault: hasDefault}
		if hasDefault {
			argument.defaultsTo = pythonText(defaultValue)
		}
		definitions = append(definitions, argument)
	}
	return definitions, nil
}

func screenArgument(name string, required bool, defaultsTo string) map[string]any {
	kind := "keyword"
	if isASCIIDigits(name) {
		kind = "positional"
	}
	return map[string]any{"name": name, "kind": kind, "required": required, "default": defaultsTo}
}

// isASCIIDigits is whether every character of text is an ASCII digit.
func isASCIIDigits(text string) bool {
	return !strings.ContainsFunc(text, func(r rune) bool { return r < '0' || r > '9' })
}

// commandArguments are the arguments of a Markdown or YAML command: those it
// declares, then those its text names that it does not; none when its
// declaration or its subcommand entries are invalid.
func commandArguments(metadata Mapping, command string) ([]any, bool) {
	definitions, err := argumentDefinitions(metadata)
	if err != nil {
		return nil, false
	}
	result := []any{}
	declared := map[string]bool{}
	for _, d := range definitions {
		result = append(result, screenArgument(d.name, d.required, d.defaultsTo))
		declared[d.name] = true
	}
	var texts []string
	for _, key := range []string{"body", "description"} {
		if value, ok := metadata.Get(key); ok {
			texts = append(texts, pythonText(value))
		}
	}
	text := strings.Join(texts, "\n")
	found := map[string]bool{}
	for i, pattern := range placeholders {
		for _, hit := range pattern.FindAllStringSubmatchIndex(text, -1) {
			// The single-brace spelling excludes the dollar and double-brace ones.
			if i == 2 && (strings.HasSuffix(text[:hit[0]], "{") || strings.HasSuffix(text[:hit[0]], "$") ||
				strings.HasPrefix(text[hit[1]:], "}")) {
				continue
			}
			found[text[hit[2]:hit[3]]] = true
		}
	}
	for _, reserved := range []string{"context", "now", "effort"} {
		delete(found, reserved)
	}
	// Named subcommand outputs are runtime values, not caller arguments.
	if entries, ok := metadata.Get("commands"); ok && entries != nil {
		list, isList := entries.([]any)
		if !isList {
			list = []any{entries}
		}
		for i, entry := range list {
			name, ok := outputName(entry, command, i+1)
			if !ok {
				return nil, false
			}
			delete(found, name)
		}
	}
	names := sortedKeys(found)
	var positional []uint64
	for _, name := range names {
		if i, err := strconv.ParseUint(name, 10, 64); err == nil && i > 0 && !declared[strconv.FormatUint(i, 10)] {
			positional = append(positional, i)
		}
	}
	slices.Sort(positional)
	for _, i := range positional {
		result = append(result, screenArgument(strconv.FormatUint(i, 10), true, ""))
	}
	for _, name := range names {
		if !declared[name] && !isASCIIDigits(name) {
			result = append(result, screenArgument(name, true, ""))
		}
	}
	return result, true
}

// truthy is value's truth as Python has it.
func truthy(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case []any:
		return len(v) > 0
	case Mapping:
		return len(v.Keys) > 0
	case map[string]any:
		return len(v) > 0
	}
	number, _ := numberValue(value)
	return number != 0
}

// title, lower and upper make a Caser for each call: a Caser keeps state
// while it converts, so one shared between goroutines races.
func title(s string) string { return cases.Title(language.Und, cases.NoLower).String(s) }

// defaultLabel is the label of a command without one: its last name, words
// split at _ and -, as Python's str.title() writes them.
func defaultLabel(name string) string {
	source := strings.NewReplacer("_", " ", "-", " ").Replace(name[strings.LastIndexByte(name, '/')+1:])
	// The whole text is lowercased at once, for a final sigma.
	lowered := []rune(lower(source))
	var b strings.Builder
	previousCased := false
	for _, c := range source {
		count := utf8.RuneCountInString(lower(string(c)))
		piece := string(lowered[:min(count, len(lowered))])
		lowered = lowered[min(count, len(lowered)):]
		if previousCased {
			b.WriteString(piece)
		} else {
			b.WriteString(title(string(c)))
		}
		previousCased = isCased(c)
	}
	return b.String()
}

// isCased is Unicode's Cased property.
func isCased(c rune) bool {
	return unicode.In(c, unicode.Lu, unicode.Ll, unicode.Lt, unicode.Other_Lowercase, unicode.Other_Uppercase)
}

// commandWords are source's words as Python's shlex.split(comments=False,
// posix=True) splits them; none when it holds none or does not split.
func commandWords(source string) ([]string, bool) {
	var words []string
	var word strings.Builder
	var quote rune
	started := false
	runes := []rune(source)
	for i := 0; i < len(runes); i++ {
		c := runes[i]
		switch {
		case quote != 0 && c == quote:
			quote = 0
		case quote == 0 && (c == '\'' || c == '"'):
			quote, started = c, true
		case quote == '\'':
			word.WriteRune(c)
		case c == '\\':
			if i++; i == len(runes) {
				return nil, false
			}
			next := runes[i]
			if quote == '"' && next != '"' && next != '\\' {
				word.WriteByte('\\')
			}
			word.WriteRune(next)
			started = true
		case quote == 0 && (c == ' ' || c == '\t' || c == '\r' || c == '\n'):
			if started {
				words = append(words, word.String())
				word.Reset()
				started = false
			}
		default:
			word.WriteRune(c)
			started = true
		}
	}
	if quote != 0 {
		return nil, false
	}
	if started {
		words = append(words, word.String())
	}
	return words, len(words) > 0
}

// outputName is the name the output of a subcommand entry, the index-th of
// command's, is known by; none for an entry that cannot be read.
func outputName(entry any, command string, index int) (string, bool) {
	var normalized Mapping
	switch e := entry.(type) {
	case string:
		words, ok := commandWords(e)
		if !ok {
			return "", false
		}
		normalized.set("path", words[0])
	case Mapping:
		if value, found := e.Get("command"); found {
			words, ok := commandWords(pythonText(value))
			if !ok {
				return "", false
			}
			normalized.set("path", words[0])
		}
		for _, key := range e.Keys {
			normalized.set(key, e.Values[key])
		}
	default:
		return "", false
	}
	if name, ok := normalized.Get("name"); ok && truthy(name) {
		return pythonText(name), true
	}
	if path, ok := normalized.Get("path"); ok && truthy(path) {
		return pathStem(pythonText(path)), true
	}
	// As the Python version names a source even when a logical name ends in
	// an extension.
	anchor, ok := pathFileName(command)
	if !ok {
		anchor = ""
	}
	if extension, has := pathExtension(command); has && slices.Contains(commandExtensions, "."+lower(extension)) {
		anchor = pathStem(command)
	}
	return strings.TrimSuffix(anchor, ".en") + "__" + strconv.Itoa(index), true
}

// sortedKeys are the keys of set, in byte order.
func sortedKeys(set map[string]bool) []string {
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}
