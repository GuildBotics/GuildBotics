package commands

import (
	"fmt"
	"os"
	"slices"
	"strings"

	"guildbotics/go/internal/wire"
)

// Which file a command name runs, and what the command declares of its
// access, as gb-config's commands.rs decides them. Names and paths are read
// as Rust's Path reads them on Unix, where the Hub runs.

// extensions are the command files' extensions, in the order a name without
// one tries them.
var extensions = []string{".md", ".py", ".sh", ".yaml", ".yml"}

// roots are where commands are looked for: the workspace's configuration,
// then the templates bundled with GuildBotics.
type roots struct{ config, templates string }

// commandProblem is why a command cannot run as named or declared, said as
// the person who named it reads it.
type commandProblem string

func (p commandProblem) Error() string { return string(p) }

// resolve is the file name runs for the member personID in a project in
// language: the first existing command file of the candidates.
func (r roots) resolve(name, language, personID string) (string, error) {
	candidates, err := r.candidates(name, language, personID)
	if err != nil {
		return "", err
	}
	for _, candidate := range candidates {
		if _, err := os.Stat(candidate); err == nil && isCommandFile(candidate) {
			return candidate, nil
		}
	}
	return "", commandProblem(fmt.Sprintf("Unable to locate command '%s'.", name))
}

// candidates are every file name may run, in order: by extension (unless
// the name has one), the member's own commands before the shared ones, each
// in the project's language, then English, then without one, in the
// workspace before the templates.
func (r roots) candidates(name, language, personID string) ([]string, error) {
	// Only the commands of the roots run, never a file named by a path.
	parts, normal := components(name)
	if name == "" || !normal {
		return nil, commandProblem(fmt.Sprintf("'%s' is not a command's name.", name))
	}
	tried := extensions
	if _, _, has := splitAtDot(parts[len(parts)-1]); has {
		tried = []string{""}
	}
	var bases []string
	if personID != "" {
		if !validPersonID(personID) {
			return nil, commandProblem(fmt.Sprintf("'%s' is not a member's ID.", personID))
		}
		bases = append(bases, "team/members/"+personID+"/commands/"+name)
	}
	bases = append(bases, "commands/"+name)
	var candidates []string
	for _, ext := range tried {
		for _, base := range bases {
			for _, variant := range localeVariants(base+ext, language) {
				candidates = append(candidates, r.config+"/"+variant, r.templates+"/"+variant)
			}
		}
	}
	return candidates, nil
}

// components are the names of a relative path, as Rust's Path::components
// reads it: empty names and a "." after the first are no names. normal is
// false for a path with a root, a leading ".", or a "..".
func components(path string) (names []string, normal bool) {
	if strings.HasPrefix(path, "/") {
		return nil, false
	}
	for i, name := range strings.Split(path, "/") {
		switch name {
		case "":
		case ".":
			if i == 0 {
				return nil, false
			}
		case "..":
			return nil, false
		default:
			names = append(names, name)
		}
	}
	return names, true
}

// fileName is the last name of path, as Rust's Path::file_name reads it:
// none for a path that ends in "..".
func fileName(path string) (string, bool) {
	var last string
	for name := range strings.SplitSeq(path, "/") {
		if name != "" && name != "." {
			last = name
		}
	}
	return last, last != "" && last != ".."
}

// splitAtDot is a file name's stem and extension, as Rust's Path splits
// them: a name that only starts with a dot has none.
func splitAtDot(file string) (stem, ext string, has bool) {
	i := strings.LastIndexByte(file, '.')
	if file == ".." || i <= 0 {
		return file, "", false
	}
	return file[:i], file[i+1:], true
}

// localeVariants are base in language, in English, and as it is.
func localeVariants(base, language string) []string {
	var variants []string
	if language != "" {
		parts, _ := components(base)
		stem, ext, has := splitAtDot(parts[len(parts)-1])
		parent := strings.Join(parts[:len(parts)-1], "/")
		named := func(suffix string) string {
			name := stem + "." + suffix
			if has {
				name += "." + ext
			}
			return parent + "/" + name
		}
		variants = append(variants, named(language), named("en"))
	}
	return append(variants, base)
}

// isCommandFile is one of the extensions, in any case, and not a reserved
// .metadata file.
func isCommandFile(file string) bool {
	name, ok := fileName(file)
	if !ok {
		return false
	}
	stem, ext, has := splitAtDot(name)
	reserved := strings.HasSuffix(stem, ".metadata") || strings.Contains(stem, ".metadata.")
	return has && slices.Contains(extensions, "."+lower(ext)) && !reserved
}

// access is what the command at file declares of the access of its runs.
// A declaration that cannot be read is refused rather than read as
// declaring nothing, which would run a read-only command as one that
// writes.
func access(file string) (wire.CommandAccess, error) {
	declared, tuples, err := metadata(file)
	if err != nil {
		return wire.CommandAccess{}, err
	}
	result := wire.CommandAccess{Inspects: []wire.CommandAccessInspectsElem{}}
	switch readOnly := declared["read_only"].(type) {
	case nil:
	case bool:
		result.ReadOnly = readOnly
	default:
		return wire.CommandAccess{}, commandProblem("Command 'read_only' must be true or false.")
	}
	invalid := commandProblem("Command 'inspects' must be a list of: diagnostics, config.")
	switch scopes := declared["inspects"].(type) {
	case nil:
	case []any:
		if tuples["inspects"] {
			return wire.CommandAccess{}, invalid
		}
		for _, scope := range scopes {
			name, _ := scope.(string)
			if name != "diagnostics" && name != "config" {
				return wire.CommandAccess{}, invalid
			}
			if elem := wire.CommandAccessInspectsElem(name); !slices.Contains(result.Inspects, elem) {
				result.Inspects = append(result.Inspects, elem)
			}
		}
	default:
		return wire.CommandAccess{}, invalid
	}
	return result, nil
}

// metadata is what the command file holds of its declaration: a Markdown
// file's frontmatter, a YAML file's mapping, a Python file's
// COMMAND_METADATA; empty for any other. A field without a value is no
// field. tuples names the fields declared as tuples.
func metadata(file string) (map[string]any, map[string]bool, error) {
	name, _ := fileName(file)
	_, ext, _ := splitAtDot(name)
	if ext != "md" && ext != "yml" && ext != "yaml" && ext != "py" {
		return map[string]any{}, nil, nil
	}
	unreadable := commandProblem(fmt.Sprintf("The declaration of %s cannot be read.", file))
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, nil, unreadable
	}
	source := strings.ReplaceAll(strings.ReplaceAll(string(data), "\r\n", "\n"), "\r", "\n")
	var declared map[string]any
	tuples := map[string]bool{}
	switch ext {
	case "py":
		declared, tuples, err = pythonMetadata(source)
	case "md":
		if front, ok := frontmatter(source); ok {
			declared, err = yamlDeclaration(front)
		}
	default:
		declared, err = yamlDeclaration(source)
	}
	if err != nil {
		return nil, nil, unreadable
	}
	for key, value := range declared {
		if value == nil {
			delete(declared, key)
		}
	}
	if declared == nil {
		declared = map[string]any{}
	}
	return declared, tuples, nil
}

func yamlDeclaration(source string) (map[string]any, error) {
	value, err := yamlValue([]byte(source))
	if err != nil {
		return nil, err
	}
	mapping, _ := value.(map[string]any)
	return mapping, nil
}

// frontmatter is a Markdown file's YAML frontmatter: from a first line
// --- to the next.
func frontmatter(text string) (string, bool) {
	first, rest, found := strings.Cut(text, "\n")
	if !found || strings.TrimRight(first, "\r") != "---" {
		return "", false
	}
	offset := 0
	for _, line := range strings.SplitAfter(rest, "\n") {
		if strings.TrimRight(line, "\r\n") == "---" {
			return rest[:offset], true
		}
		offset += len(line)
	}
	return "", false
}
