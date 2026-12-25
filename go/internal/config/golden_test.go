package config

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"guildbotics/go/internal/base"
)

// Commands resolve, declare, and run in their team as
// records/golden/commands.json has them. What a command declares is also
// what the Python guest parses, which tests/guildbotics/
// test_commands_golden.py checks; resolution and the team are the host's
// alone.

// templatesDir is absolute, as the host names its roots.
var templatesDir, _ = filepath.Abs("../../../guildbotics/templates")

func goldenRecord(t *testing.T, name string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("../../../records/golden", name))
	if err != nil {
		t.Fatal(err)
	}
	value, err := base.ParseJSON(data)
	if err != nil {
		t.Fatal(err)
	}
	return value.(map[string]any)
}

// fixturePath is path as the fixture names it: under one of roots, by name.
func fixturePath(t *testing.T, path string, roots [][2]string) string {
	t.Helper()
	for _, root := range roots {
		if rest, err := filepath.Rel(root[1], path); err == nil && !strings.HasPrefix(rest, "..") {
			return root[0] + "/" + filepath.ToSlash(rest)
		}
	}
	t.Fatal(path)
	return ""
}

// goldenAccess is what the command declares as the fixture spells it; nil
// when refused.
func goldenAccess(path string) any {
	access, err := CommandRoots{Config: filepath.Dir(path)}.Access(path)
	if err != nil {
		return nil
	}
	inspects := []any{}
	for _, scope := range access.Inspects {
		inspects = append(inspects, string(scope))
	}
	slices.SortFunc(inspects, func(a, b any) int { return strings.Compare(a.(string), b.(string)) })
	return map[string]any{"read_only": access.ReadOnly, "inspects": inspects}
}

func goldenMetadata(path string) any {
	declared, err := CommandRoots{Config: filepath.Dir(path)}.Metadata(path)
	if err != nil {
		return nil
	}
	return declared.Metadata.Plain()
}

// declaredAsParsed is what the Python version's parse declares, as a
// command's metadata reads it: a field without a value is no field.
func declaredAsParsed(parsed any) any {
	fields, ok := parsed.(map[string]any)
	if !ok {
		return parsed
	}
	kept := map[string]any{}
	for key, value := range fields {
		if value != nil {
			kept[key] = value
		}
	}
	return kept
}

func TestTheBundledCommandsResolveAndDeclareAsTheFixtureHasThem(t *testing.T) {
	t.Parallel()
	bundled := goldenRecord(t, "commands.json")["bundled"].(map[string]any)
	r := CommandRoots{Config: filepath.Join(t.TempDir(), "config"), Templates: templatesDir}
	for key, expected := range bundled["resolved"].(map[string]any) {
		name, language, _ := strings.Cut(key, "@")
		var found any
		if path, err := r.Resolve(name, language, ""); err == nil {
			found = fixturePath(t, path, [][2]string{{"templates", r.Templates}})
		}
		if found != expected {
			t.Errorf("%s: %v", key, found)
		}
	}
	for file, expected := range bundled["access"].(map[string]any) {
		path := filepath.Join(r.Templates, filepath.FromSlash(strings.TrimPrefix(file, "templates/")))
		if got := goldenAccess(path); !reflect.DeepEqual(got, expected) {
			t.Errorf("%s: %v", file, got)
		}
	}
	for file, expected := range bundled["python_metadata"].(map[string]any) {
		path := filepath.Join(r.Templates, filepath.FromSlash(strings.TrimPrefix(file, "templates/")))
		if got := goldenMetadata(path); !reflect.DeepEqual(got, declaredAsParsed(expected)) {
			t.Errorf("%s: %v", file, got)
		}
	}
}

func TestAModuleDeclaresAsTheFixtureHasIt(t *testing.T) {
	t.Parallel()
	for _, c := range goldenRecord(t, "commands.json")["python_sources"].([]any) {
		c := c.(map[string]any)
		path := filepath.Join(t.TempDir(), "command.py")
		putFile(t, path, c["source"].(string))
		expected := c["expected"].(map[string]any)
		if got := goldenMetadata(path); !reflect.DeepEqual(got, declaredAsParsed(expected["metadata"])) {
			t.Errorf("%s: metadata %v", c["id"], got)
		}
		if got := goldenAccess(path); !reflect.DeepEqual(got, expected["access"]) {
			t.Errorf("%s: access %v", c["id"], got)
		}
	}
}

func goldenTeam(config, identity string) any {
	team, err := LoadTeam(config, identity)
	if err != nil {
		return nil
	}
	members := []any{}
	for _, m := range team.Members {
		members = append(members, map[string]any{"person_id": m.PersonID, "name": m.Name, "person_type": m.PersonType, "is_active": m.IsActive})
	}
	var person any
	if id := team.DefaultPersonID(); id != "" {
		person = id
	}
	return map[string]any{"language": team.Language, "default_person_id": person, "members": members}
}

func TestAWorkspaceIsReadAsTheFixtureHasIt(t *testing.T) {
	t.Parallel()
	for _, c := range goldenRecord(t, "commands.json")["workspaces"].([]any) {
		c := c.(map[string]any)
		root := t.TempDir()
		config, identity := filepath.Join(root, "config"), filepath.Join(root, "identity")
		files := c["config"].(map[string]any)
		for name, text := range files {
			putFile(t, filepath.Join(config, filepath.FromSlash(name)), text.(string))
		}
		for name, text := range c["identity"].(map[string]any) {
			putFile(t, filepath.Join(identity, ".guildbotics", "config", filepath.FromSlash(name)), text.(string))
		}
		r := CommandRoots{Config: config, Templates: templatesDir}
		resolved := map[string]any{}
		for _, each := range c["resolve"].([]any) {
			each := each.([]any)
			name, language := each[0].(string), each[1].(string)
			person, named := each[2].(string)
			key := name + "@" + language + "@None"
			if named {
				key = name + "@" + language + "@" + person
			}
			path, err := r.Resolve(name, language, person)
			var problem *CommandProblem
			switch {
			case err == nil:
				resolved[key] = fixturePath(t, path, [][2]string{{"config", config}, {"templates", r.Templates}})
			case errors.As(err, &problem) && problem.kind == problemInvalidPerson:
				resolved[key] = "invalid person"
			default:
				resolved[key] = nil
			}
		}
		declared := map[string]any{}
		for name := range files {
			extension, _ := pathExtension(name)
			if strings.HasPrefix(name, "commands/") && slices.Contains([]string{"md", "py", "sh", "yaml", "yml"}, extension) &&
				!strings.Contains(name, ".metadata.") {
				declared[name] = goldenAccess(filepath.Join(config, filepath.FromSlash(name)))
			}
		}
		read := map[string]any{"resolved": resolved, "access": declared, "team": goldenTeam(config, identity)}
		if !reflect.DeepEqual(read, c["expected"]) {
			t.Errorf("%s: %v", c["id"], read)
		}
	}
}
