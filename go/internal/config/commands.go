package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/wire"
)

// Which file a command name runs, and what the command declares of its
// access, as the Python version decides them (guildbotics/commands/
// discovery.py, metadata.py). Command names and the relative paths under the
// roots are read with '/' as Rust's Path reads them on Unix, where the Hub
// runs.

// commandExtensions are the command files' extensions, in the order a name
// without one tries them.
var commandExtensions = []string{".md", ".py", ".sh", ".yaml", ".yml"}

// CommandRoots are where commands are looked for: the workspace's
// configuration, then the templates bundled with GuildBotics.
type CommandRoots struct{ Config, Templates string }

// area is the directory whose files path, spelled under one of the roots, is
// one of: the managed one that holds the configuration, or the templates.
func (r CommandRoots) area(path string) base.Area {
	if r.Templates != "" && pathWithin(path, filepath.Clean(r.Templates)) {
		return base.Area(r.Templates)
	}
	return View{r.Config}.area()
}

// Read is the file at path, of one of the roots.
func (r CommandRoots) Read(path string) ([]byte, error) {
	path = filepath.Clean(path)
	return r.area(path).Read(path)
}

// isFile is whether path, of one of the roots, is a regular file. One that
// cannot be told, such as a link, is an error, not a missing file.
func (r CommandRoots) isFile(path string) (bool, error) {
	path = filepath.Clean(path)
	info, err := r.area(path).Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil && info.Mode().IsRegular(), err
}

type problemKind int

const (
	problemInvalidPerson problemKind = iota
	problemInvalidName
	problemNotFound
	problemUnreadableDeclaration
	problemInvalidReadOnly
	problemInvalidInspects
)

// CommandProblem is why a command cannot run as named or declared. A
// declaration that cannot be read is refused rather than read as declaring
// nothing: that would run a command declared read-only as one that writes.
type CommandProblem struct {
	kind    problemKind
	subject string
}

func (p *CommandProblem) Error() string {
	switch p.kind {
	case problemInvalidPerson:
		return fmt.Sprintf("'%s' is not a member's ID.", p.subject)
	case problemInvalidName:
		return fmt.Sprintf("'%s' is not a command's name.", p.subject)
	case problemNotFound:
		return fmt.Sprintf("Unable to locate command '%s'.", p.subject)
	case problemUnreadableDeclaration:
		return fmt.Sprintf("The declaration of %s cannot be read.", p.subject)
	case problemInvalidReadOnly:
		return "Command 'read_only' must be true or false."
	}
	return "Command 'inspects' must be a list of: diagnostics, config."
}

// Resolve is the file name runs for the member personID ("" for none) in a
// project in language: the first existing command file of the candidates. A
// link among those before it is an error: passing it over would run another
// file than the one put there.
func (r CommandRoots) Resolve(name, language, personID string) (string, error) {
	candidates, err := r.Candidates(name, language, personID)
	if err != nil {
		return "", err
	}
	for _, path := range candidates {
		if !isCommandFile(path) {
			continue
		}
		if found, err := r.isFile(path); err != nil || found {
			return path, err
		}
	}
	return "", &CommandProblem{problemNotFound, name}
}

// Candidates are every file name may run, in order: by extension (unless the
// name has one), the member's own commands before the shared ones, each in
// the project's language, then English, then without one, in the workspace
// before the templates.
func (r CommandRoots) Candidates(name, language, personID string) ([]string, error) {
	// Only the commands of the roots run, never a file named by a path.
	if _, normal := pathNames(name); name == "" || !normal {
		return nil, &CommandProblem{problemInvalidName, name}
	}
	extensions := commandExtensions
	if _, has := pathExtension(name); has {
		extensions = []string{""}
	}
	var bases []string
	if personID != "" {
		if !ValidPersonID(personID) {
			return nil, &CommandProblem{problemInvalidPerson, personID}
		}
		bases = append(bases, "team/members/"+personID+"/commands/"+name)
	}
	bases = append(bases, "commands/"+name)
	var candidates []string
	for _, extension := range extensions {
		for _, base := range bases {
			for _, variant := range localeVariants(base+extension, language) {
				candidates = append(candidates, under(r.Config, variant), under(r.Templates, variant))
			}
		}
	}
	return candidates, nil
}

// under is relative ('/'-separated) under root, joined as Rust's Path::join
// joins them: without cleaning either.
func under(root, relative string) string {
	relative = filepath.FromSlash(relative)
	if filepath.IsAbs(relative) {
		return relative
	}
	if root == "" || os.IsPathSeparator(root[len(root)-1]) {
		return root + relative
	}
	return root + string(filepath.Separator) + relative
}

// localeVariants are base in language, in English, and as it is.
func localeVariants(base, language string) []string {
	var variants []string
	if language != "" {
		names, _ := pathNames(base)
		file := names[len(names)-1]
		stem, extension, has := splitAtDot(file)
		parent := strings.Join(names[:len(names)-1], "/")
		named := func(suffix string) string {
			name := stem + "." + suffix
			if has {
				name += "." + extension
			}
			return parent + "/" + name
		}
		variants = append(variants, named(language), named("en"))
	}
	return append(variants, base)
}

// pathNames are the names of a relative path, as Rust's Path::components
// reads it: empty names and a "." after the first are no names. normal is
// false for a path with a root, a leading ".", or a "..".
func pathNames(path string) (names []string, normal bool) {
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

// pathFileName is the last name of path, as Rust's Path::file_name reads
// it: none for a path that ends in "..", or that has no name.
func pathFileName(path string) (string, bool) {
	path = filepath.ToSlash(path)
	var last string
	for i, name := range strings.Split(path, "/") {
		if name != "" && (name != "." || i == 0) {
			last = name
		}
	}
	return last, last != "" && last != "." && last != ".."
}

// splitAtDot is a file name's stem and extension, as Rust's Path splits
// them: a name that only starts with a dot has none.
func splitAtDot(file string) (stem, extension string, has bool) {
	i := strings.LastIndexByte(file, '.')
	if file == ".." || i <= 0 {
		return file, "", false
	}
	return file[:i], file[i+1:], true
}

// pathExtension is Rust's Path::extension, without its dot.
func pathExtension(path string) (string, bool) {
	file, ok := pathFileName(path)
	if !ok {
		return "", false
	}
	_, extension, has := splitAtDot(file)
	return extension, has
}

// pathStem is Rust's Path::file_stem, "" for none.
func pathStem(path string) string {
	file, ok := pathFileName(path)
	if !ok {
		return ""
	}
	stem, _, _ := splitAtDot(file)
	return stem
}

// isCommandFile is whether path has one of the extensions, in any case, and
// is no reserved .metadata file.
func isCommandFile(path string) bool {
	file, ok := pathFileName(path)
	if !ok {
		return false
	}
	stem, extension, has := splitAtDot(file)
	reserved := strings.HasSuffix(stem, ".metadata") || strings.Contains(stem, ".metadata.")
	return has && slices.Contains(commandExtensions, "."+lower(extension)) && !reserved
}

// Access is what the command at path declares of the access of its
// AI CLI turns.
func (r CommandRoots) Access(path string) (wire.CommandAccess, error) {
	declared, err := r.Metadata(path)
	if err != nil {
		return wire.CommandAccess{}, err
	}
	return declaredAccess(declared)
}

// declaredAccess is what declared says of the access of the command's AI CLI
// turns.
func declaredAccess(declared Declaration) (wire.CommandAccess, error) {
	access := wire.CommandAccess{Inspects: []wire.CommandAccessInspectsElem{}}
	switch readOnly := declared.Metadata.Values["read_only"].(type) {
	case nil:
		if _, found := declared.Metadata.Get("read_only"); found {
			return wire.CommandAccess{}, &CommandProblem{kind: problemInvalidReadOnly}
		}
	case bool:
		access.ReadOnly = readOnly
	default:
		return wire.CommandAccess{}, &CommandProblem{kind: problemInvalidReadOnly}
	}
	invalid := &CommandProblem{kind: problemInvalidInspects}
	inspects, found := declared.Metadata.Get("inspects")
	if !found {
		return access, nil
	}
	scopes, ok := inspects.([]any)
	if !ok || slices.Contains(declared.Tuples, "inspects") {
		return wire.CommandAccess{}, invalid
	}
	for _, scope := range scopes {
		name, _ := scope.(string)
		if name != "diagnostics" && name != "config" {
			return wire.CommandAccess{}, invalid
		}
		// A set of scopes, as the Python version keeps them.
		if scope := wire.CommandAccessInspectsElem(name); !slices.Contains(access.Inspects, scope) {
			access.Inspects = append(access.Inspects, scope)
		}
	}
	return access, nil
}

// Metadata is the metadata the command file holds: a Markdown file's
// frontmatter, a YAML file's mapping, a Python file's COMMAND_METADATA; empty
// for any other. A field without a value is no field, as the Python version
// reads it.
func (r CommandRoots) Metadata(path string) (Declaration, error) {
	extension, _ := pathExtension(path)
	if extension != "md" && extension != "yml" && extension != "yaml" && extension != "py" {
		return emptyDeclaration(), nil
	}
	unreadable := &CommandProblem{problemUnreadableDeclaration, path}
	data, err := r.Read(path)
	if base.IsManagedLink(err) {
		return Declaration{}, err
	}
	if err != nil || !utf8.Valid(data) {
		return Declaration{}, unreadable
	}
	declared, err := sourceMetadata(extension, string(data))
	if err != nil {
		return Declaration{}, unreadable
	}
	return declared, nil
}

func emptyDeclaration() Declaration { return Declaration{Metadata: Mapping{Values: map[string]any{}}} }

// sourceMetadata is the metadata text holds as the source of a command with
// extension.
func sourceMetadata(extension, text string) (Declaration, error) {
	// As the Python version splits lines: at \r\n, \r and \n.
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	declared := emptyDeclaration()
	switch extension {
	case "py":
		var err error
		if declared, err = pythonDeclaration(text); err != nil {
			return Declaration{}, err
		}
	case "md", "yml", "yaml":
		source, found := text, true
		if extension == "md" {
			source, found = frontmatter(text)
		}
		if found {
			value, err := parseYAMLOrdered(source)
			if err != nil {
				return Declaration{}, err
			}
			if mapping, ok := value.(Mapping); ok {
				declared.Metadata = mapping
			}
		}
	}
	var kept Mapping
	for _, key := range declared.Metadata.Keys {
		if value := declared.Metadata.Values[key]; value != nil {
			kept.set(key, value)
		}
	}
	if kept.Values == nil {
		kept.Values = map[string]any{}
	}
	declared.Metadata = kept
	return declared, nil
}

// frontmatter is a Markdown file's YAML frontmatter: from a first line ---
// to the next.
func frontmatter(text string) (string, bool) {
	start, end, ok := frontmatterSpan(text)
	return text[start:end], ok
}

// frontmatterSpan is where the frontmatter is in text.
func frontmatterSpan(text string) (start, end int, ok bool) {
	first, rest, found := strings.Cut(text, "\n")
	if !found || strings.TrimRight(first, "\r") != "---" {
		return 0, 0, false
	}
	start = len(first) + 1
	offset := 0
	for _, line := range strings.SplitAfter(rest, "\n") {
		if strings.TrimRight(line, "\r\n") == "---" {
			return start, start + offset, true
		}
		offset += len(line)
	}
	return 0, 0, false
}
