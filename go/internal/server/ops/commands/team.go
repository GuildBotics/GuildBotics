package commands

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/text/cases"
	textlanguage "golang.org/x/text/language"
)

// The team a run is for, as much of it as choosing its member needs; the
// configuration's full reading is gb-config's (#630).

var (
	identityFields      = []string{"person_id", "name", "person_type", "account_info", "profile", "speaking_style", "relationships"}
	participationFields = []string{"is_active", "profile", "message_channels", "routine_commands", "task_schedules"}
)

// member is one member of the team.
type member struct {
	PersonID, Name, PersonType string
	IsActive                   bool
}

// team is the project's language, its configured default member, and the
// members this machine has the identities of.
type team struct {
	Language          string
	ConfiguredDefault string
	Members           []member
	// Project is project.yml.
	Project map[string]any
}

// configError is a configuration file that cannot be read as it must be.
type configError struct {
	Path string
	Err  error
}

func (e *configError) Error() string { return e.Path + ": " + e.Err.Error() }

// yamlMapping is the YAML mapping in path.
func yamlMapping(path string) (map[string]any, error) {
	text, err := os.ReadFile(path)
	if err != nil {
		return nil, &configError{path, errors.New("cannot read configuration")}
	}
	value, err := yamlValue(text)
	if err != nil {
		return nil, &configError{path, errors.New("configuration is not a YAML mapping")}
	}
	mapping, ok := value.(map[string]any)
	if !ok {
		return nil, &configError{path, errors.New("configuration is not a YAML mapping")}
	}
	return mapping, nil
}

// memberFile is one of a member's two files, holding only its own fields.
func memberFile(path string, fields []string) (map[string]any, error) {
	file, err := yamlMapping(path)
	if err != nil {
		return nil, err
	}
	if profile, ok := file["profile"]; ok {
		if _, ok := profile.(map[string]any); !ok && profile != nil {
			return nil, &configError{path, errors.New("profile is not a YAML mapping")}
		}
	}
	var misplaced []string
	for key := range file {
		if !slices.Contains(fields, key) {
			misplaced = append(misplaced, key)
		}
	}
	if len(misplaced) > 0 {
		slices.Sort(misplaced)
		return nil, &configError{path, errors.New("fields that belong in the other file: " + strings.Join(misplaced, ", "))}
	}
	return file, nil
}

func text(file map[string]any, key, path string) (string, error) {
	switch value := file[key].(type) {
	case nil:
		return "", nil
	case string:
		return value, nil
	}
	return "", &configError{path, fmt.Errorf("%s must be a string", key)}
}

// loadTeam reads the team of config, with its members' identities under
// identityRoot. A member whose identity this machine does not have is left
// out.
func loadTeam(config, identityRoot string) (team, error) {
	projectPath := filepath.Join(config, "team", "project.yml")
	project, err := yamlMapping(projectPath)
	if err != nil {
		return team{}, err
	}
	language, err := text(project, "language", projectPath)
	if err != nil {
		return team{}, err
	}
	configured, err := text(project, "default_person_id", projectPath)
	if err != nil {
		return team{}, err
	}
	t := team{Language: languageCode(language), ConfiguredDefault: configured, Project: project}
	entries, _ := os.ReadDir(filepath.Join(config, "team", "members"))
	identities := filepath.Join(identityRoot, ".guildbotics", "config", "team", "members")
	for _, entry := range entries {
		dir := filepath.Join(config, "team", "members", entry.Name())
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			continue
		}
		if info, err := os.Stat(filepath.Join(dir, "member.yml")); err != nil || !info.Mode().IsRegular() {
			continue
		}
		identityPath := filepath.Join(identities, entry.Name(), "identity.yml")
		if info, err := os.Stat(identityPath); err != nil || !info.Mode().IsRegular() {
			continue
		}
		if !validPersonID(entry.Name()) {
			return team{}, &configError{identityPath, fmt.Errorf("%s is not a member ID", entry.Name())}
		}
		identity, err := memberFile(identityPath, identityFields)
		if err != nil {
			return team{}, err
		}
		participationPath := filepath.Join(dir, "member.yml")
		participation, err := memberFile(participationPath, participationFields)
		if err != nil {
			return team{}, err
		}
		m := member{}
		if m.PersonID, err = text(identity, "person_id", identityPath); err != nil {
			return team{}, err
		}
		if m.PersonID != entry.Name() {
			return team{}, &configError{identityPath, errors.New("the member's ID is not its directory's name")}
		}
		name, ok := identity["name"].(string)
		if !ok {
			return team{}, &configError{identityPath, errors.New("name is required")}
		}
		m.Name = name
		if m.PersonType, err = text(identity, "person_type", identityPath); err != nil {
			return team{}, err
		}
		if value, found := participation["is_active"]; found {
			if m.IsActive, ok = laxBool(value); !ok {
				return team{}, &configError{participationPath, errors.New("is_active must be true or false")}
			}
		}
		t.Members = append(t.Members, m)
	}
	return t, nil
}

// defaultPersonID is the member a run that names none runs as: the
// configured default, else the first active member that is not a human, by
// ID.
func (t team) defaultPersonID() string {
	if t.ConfiguredDefault != "" {
		return t.ConfiguredDefault
	}
	var candidates []string
	for _, m := range t.Members {
		if m.IsActive && m.PersonType != "human" {
			candidates = append(candidates, m.PersonID)
		}
	}
	slices.Sort(candidates)
	if len(candidates) == 0 {
		return ""
	}
	return candidates[0]
}

// find is the member identifier names: by ID, else by name, ignoring case.
func (t team) find(identifier string) (member, bool) {
	wanted := lower(identifier)
	for _, byName := range []bool{false, true} {
		for _, m := range t.Members {
			if !byName && lower(m.PersonID) == wanted || byName && lower(m.Name) == wanted {
				return m, true
			}
		}
	}
	return member{}, false
}

// person is the member a run executes as: the one named, or the team's
// default.
func (t team) person(named *string) (member, *Refusal) {
	var available []string
	for _, m := range t.Members {
		if m.Name != "" && lower(m.Name) != lower(m.PersonID) {
			available = append(available, m.PersonID+" ("+m.Name+")")
		} else {
			available = append(available, m.PersonID)
		}
	}
	slices.Sort(available)
	listed := "none"
	if len(available) > 0 {
		listed = strings.Join(available, ", ")
	}
	identifier := t.defaultPersonID()
	if named != nil {
		identifier = *named
	}
	if identifier == "" {
		return member{}, &Refusal{Status: 400, Code: "person_selection_required", Params: []string{"available", listed},
			Context: map[string]any{"available": orEmpty(available)}}
	}
	m, ok := t.find(identifier)
	if !ok {
		return member{}, &Refusal{Status: 400, Code: "person_not_found", Key: "app_api.errors.person_not_found.with_available",
			Params: []string{"person", identifier, "available", listed}, Context: map[string]any{"identifier": identifier, "available": orEmpty(available)}}
	}
	return m, nil
}

func orEmpty(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

// laxBool reads a boolean as pydantic does: true, 1, or a word such as yes.
func laxBool(value any) (bool, bool) {
	switch v := value.(type) {
	case bool:
		return v, true
	case int:
		return v == 1, v == 0 || v == 1
	case float64:
		return v == 1, v == 0 || v == 1
	case string:
		switch lower(v) {
		case "1", "on", "t", "true", "y", "yes":
			return true, true
		case "0", "off", "f", "false", "n", "no":
			return false, true
		}
	}
	return false, false
}

// lower is text in lowercase, as Rust's to_lowercase has it.
func lower(text string) string { return cases.Lower(textlanguage.Und).String(text) }

// languageCode is a tag's language (ja-JP is ja), English when it names none.
func languageCode(tag string) string {
	primary, _, _ := strings.Cut(strings.TrimSpace(tag), "-")
	primary, _, _ = strings.Cut(primary, "_")
	if len(primary) >= 2 && len(primary) <= 3 && !strings.ContainsFunc(primary, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z')
	}) {
		return strings.ToLower(primary)
	}
	return "en"
}

// validPersonID is a member's ID: [a-z0-9_-]+, no Windows device name.
func validPersonID(value string) bool {
	reserved := slices.Contains([]string{"con", "prn", "aux", "nul"}, value) ||
		len(value) == 4 && (strings.HasPrefix(value, "com") || strings.HasPrefix(value, "lpt")) && value[3] >= '1' && value[3] <= '9'
	return value != "" && !reserved && !strings.ContainsFunc(value, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' && r != '-'
	})
}
