package config

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"

	"guildbotics/go/internal/base"
)

// The team a command runs in, as far as running one needs it: the project's
// language and default member, and each member the workspace holds a
// participation (member.yml) of, joined with its identity (identity.yml) in
// the machine's identity root. Only the fields running a command reads are
// checked here; whatever reads the others checks them.

var (
	identityFields      = []string{"person_id", "name", "person_type", "account_info", "profile", "speaking_style"}
	participationFields = []string{"is_active", "profile", "message_channels", "routine_commands", "task_schedules"}
)

// Member is one member, as running a command names it.
type Member struct {
	PersonID, Name, PersonType string
	IsActive                   bool
}

// Team is the team of a workspace.
type Team struct {
	// Language is the project's language, as the language code of its tag (ja).
	Language          string
	configuredDefault string
	Members           []Member
	recovered         map[string]Mapping
}

// ValidPersonID is whether value is a member's ID: a directory name on every
// operating system.
func ValidPersonID(value string) bool {
	reserved := slices.Contains([]string{"con", "prn", "aux", "nul"}, value) ||
		len(value) == 4 && (strings.HasPrefix(value, "com") || strings.HasPrefix(value, "lpt")) && '1' <= value[3] && value[3] <= '9'
	return value != "" && !reserved && !strings.ContainsFunc(value, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' && r != '-'
	})
}

// ValidMemberDirectoryName is whether value may name a stored member
// directory, which need not be a valid ID: the configuration editor
// addresses one to repair or remove what is stored under it.
func ValidMemberDirectoryName(value string) bool {
	return value != "" && value != "." && value != ".." &&
		!strings.ContainsFunc(value, func(r rune) bool { return !printable(r) || r == '/' || r == '\\' || r == ':' }) &&
		!strings.HasSuffix(value, ".") && !strings.HasSuffix(value, " ")
}

// printable is Python's str.isprintable of one character: neither a
// control, a format or a private character, nor a separator but the space.
func printable(c rune) bool {
	format := c == 0xad || 0x600 <= c && c <= 0x605 || c == 0x61c || c == 0x6dd || c == 0x70f || c == 0x180e ||
		0x200b <= c && c <= 0x200f || 0x202a <= c && c <= 0x202e || 0x2060 <= c && c <= 0x206f ||
		c == 0xfeff || 0xfff9 <= c && c <= 0xfffb
	private := 0xe000 <= c && c <= 0xf8ff || c >= 0xf0000
	return !(unicode.IsControl(c) || format || private || unicode.Is(unicode.White_Space, c) && c != ' ')
}

// PrefixConflict is a member whose secret keys other stored identities share.
type PrefixConflict struct {
	PersonID string
	// Conflicting are the other identities' directory names, sorted.
	Conflicting []string
}

func (e *PrefixConflict) Error() string {
	return e.PersonID + " shares its secret keys with " + strings.Join(e.Conflicting, ", ")
}

func upper(s string) string { return cases.Upper(language.Und).String(s) }

func secretPrefixOf(name string) string {
	return upper(strings.ReplaceAll(name, "-", "_")) + "_"
}

// PersonSecretName is how the secret name of personID is spelled
// (ALICE_SLACK_BOT_TOKEN), to name it to a person; reading it goes through
// PersonSecretPrefix.
func PersonSecretName(personID, name string) string { return secretPrefixOf(personID) + name }

// PersonSecretPrefix is the only way to a member's secret keys: the prefix
// personID alone owns (ALICE_BAK_). Every identity stored under identityRoot
// counts, those awaiting repair included, and the directory is read on every
// call, so a collision that appears later withholds the keys from then on
// (a *PrefixConflict).
func PersonSecretPrefix(identityRoot, personID string) (string, error) {
	prefix := secretPrefixOf(personID)
	identities := View{filepath.Join(identityRoot, ".guildbotics", "config")}
	entries, err := identities.ReadDir("team/members")
	if err != nil {
		return "", err
	}
	var conflicting []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.Type().IsRegular() || name == personID || !ValidMemberDirectoryName(name) || secretPrefixOf(name) != prefix {
			continue
		}
		identity, err := identities.Stat("team/members/" + name + "/identity.yml")
		if err != nil {
			return "", err
		}
		if identity != nil && identity.Mode().IsRegular() {
			conflicting = append(conflicting, name)
		}
	}
	if len(conflicting) == 0 {
		return prefix, nil
	}
	slices.Sort(conflicting)
	return "", &PrefixConflict{PersonID: personID, Conflicting: conflicting}
}

// LoadTeam reads the team of the workspace whose configuration is config,
// with its members' identities under identityRoot. A member whose identity
// this machine does not have is left out, as the Python version leaves it
// out; a member's file that is not its own is refused. A file that cannot be
// read as it must be, one behind a link included, is a *FileError.
func LoadTeam(config, identityRoot string) (Team, error) {
	return LoadScheduledTeam(config, identityRoot, nil)
}

// LastParticipation looks up the last member.yml accepted by a running worker.
type LastParticipation func(person string) *Mapping

// LoadScheduledTeam uses the last accepted participation for invalid member.yml content.
// Identity, path and access errors still fail the run.
func LoadScheduledTeam(config, identityRoot string, previous LastParticipation) (Team, error) {
	projectPath := filepath.Join(config, "team", "project.yml")
	project, err := yamlMappingFile(config, projectFile)
	if err != nil {
		return Team{}, err
	}
	tag, err := stringField(project, "language", projectPath)
	if err != nil {
		return Team{}, err
	}
	configured, err := stringField(project, "default_person_id", projectPath)
	if err != nil {
		return Team{}, err
	}
	team := Team{Language: LanguageCode(tag), configuredDefault: configured}
	workspace := View{config}
	members := filepath.Join(config, "team", "members")
	entries, err := workspace.ReadDir("team/members")
	if err != nil {
		return Team{}, WrapFile(members, err)
	}
	identities := filepath.Join(identityRoot, ".guildbotics", "config")
	for _, entry := range entries {
		name := entry.Name()
		directory := filepath.Join(members, name)
		info, err := workspace.Stat("team/members/" + name)
		if err != nil {
			return Team{}, WrapFile(directory, err)
		}
		if info == nil || !info.IsDir() {
			continue
		}
		participationPath := filepath.Join(directory, "member.yml")
		if info, err = workspace.Stat("team/members/" + name + "/member.yml"); err != nil {
			return Team{}, WrapFile(participationPath, err)
		}
		if info == nil {
			continue
		}
		identityPath := filepath.Join(identities, "team", "members", name, "identity.yml")
		if info, err = (View{identities}).Stat("team/members/" + name + "/identity.yml"); err != nil {
			return Team{}, WrapFile(identityPath, err)
		}
		if info == nil {
			slog.Warn(fmt.Sprintf("Member %s has no identity; it is left out of the team.", name))
			continue
		}
		if !ValidPersonID(name) {
			return Team{}, WrapFile(identityPath, fmt.Errorf("%s is not a member ID", name))
		}
		identity, err := memberFile(identities, "team/members/"+name+"/identity.yml", identityFields)
		if err != nil {
			return Team{}, err
		}
		participation, err := ReadParticipation(config, name)
		if _, invalid := errors.AsType[invalidContent](err); previous != nil && invalid {
			if saved := previous(name); saved != nil {
				participation, err = *saved, nil
				if team.recovered == nil {
					team.recovered = make(map[string]Mapping)
				}
				team.recovered[name] = participation
			}
		}
		if err != nil {
			return Team{}, err
		}
		var m Member
		if m.PersonID, err = stringField(identity, "person_id", identityPath); err != nil {
			return Team{}, err
		}
		if m.PersonID != name {
			return Team{}, WrapFile(identityPath, errors.New("the member's ID is not its directory's name"))
		}
		value, _ := identity.Get("name")
		var ok bool
		if m.Name, ok = value.(string); !ok {
			return Team{}, WrapFile(identityPath, errors.New("name is required"))
		}
		if m.PersonType, err = stringField(identity, "person_type", identityPath); err != nil {
			return Team{}, err
		}
		m.IsActive, _ = participation.Values["is_active"].(bool)
		team.Members = append(team.Members, m)
	}
	return team, nil
}

// Humans are the IDs of the people registered on the Hub, in whichever of its
// workspaces, so that those of one identityRoot are all of them. except, whose
// file may need repair, is left out.
func Humans(identityRoot, except string) ([]string, error) {
	identities := View{filepath.Join(identityRoot, ".guildbotics", "config")}
	entries, err := identities.ReadDir("team/members")
	if err != nil {
		return nil, err
	}
	var humans []string
	for _, entry := range entries {
		file := "team/members/" + entry.Name() + "/identity.yml"
		if !entry.IsDir() || entry.Name() == except {
			continue
		}
		info, err := identities.Stat(file)
		if err != nil {
			return nil, err
		}
		if info == nil {
			continue
		}
		identity, err := yamlMappingFile(identities.config, file)
		if err != nil {
			return nil, err
		}
		if identity.Values["person_type"] == "human" {
			humans = append(humans, entry.Name())
		}
	}
	return humans, nil
}

// Instructs is whether the posts of a member of this type are instructions to
// the team: an AI member's are, and a person's while humans, those of the
// Hub, are that person alone. With several, whose contract the work would use
// is unknown.
func Instructs(personType string, humans []string) bool {
	return personType == "agent" || personType == "human" && len(humans) == 1
}

// AgentNames includes inactive authors so their past comments keep their display names.
func (t Team) AgentNames() map[string]string {
	names := map[string]string{}
	for _, m := range t.Members {
		if m.PersonType == "agent" {
			names[m.PersonID] = m.Name
		}
	}
	return names
}

// DefaultPersonID is the member a run that names none runs as: the
// configured default, else the first active member that is not a human, by
// ID; "" when there is none.
func (t Team) DefaultPersonID() string {
	if t.configuredDefault != "" {
		return t.configuredDefault
	}
	var candidates []string
	for _, m := range t.Members {
		if m.IsActive && m.PersonType != "human" {
			candidates = append(candidates, m.PersonID)
		}
	}
	if len(candidates) == 0 {
		return ""
	}
	return slices.Min(candidates)
}

func lower(s string) string { return cases.Lower(language.Und).String(s) }

// Find is the member identifier names: by ID, else by name, ignoring case
// as lowercase (where the Python version folds case, which differs only for
// a few letters such as ß).
func (t Team) Find(identifier string) (Member, bool) {
	wanted := lower(identifier)
	for _, byName := range []bool{false, true} {
		for _, m := range t.Members {
			if !byName && lower(m.PersonID) == wanted || byName && lower(m.Name) == wanted {
				return m, true
			}
		}
	}
	return Member{}, false
}

// ScreenSummary is the team as the command executor picker shows it, read
// from the same participation and identity files.
func (t Team) ScreenSummary(config string) (map[string]any, error) {
	project, err := yamlMappingFile(config, projectFile)
	if err != nil {
		return nil, err
	}
	members := []any{}
	for _, m := range t.Members {
		members = append(members, map[string]any{"person_id": m.PersonID, "name": m.Name,
			"person_type": m.PersonType, "is_active": m.IsActive})
	}
	name, _ := project.Values["name"].(string)
	languageName := t.Language
	switch t.Language {
	case "ja":
		languageName = "日本語"
	case "en":
		languageName = "English"
	}
	return map[string]any{
		"project":           map[string]any{"name": name, "language_code": t.Language, "language_name": languageName},
		"members":           members,
		"default_person_id": t.DefaultPersonID(),
		"problem":           "",
	}, nil
}

// laxBool is a boolean as pydantic reads one: true, 1, or a word such as yes.
func laxBool(value any) (bool, bool) {
	switch v := value.(type) {
	case bool:
		return v, true
	case string:
		switch lower(v) {
		case "1", "on", "t", "true", "y", "yes":
			return true, true
		case "0", "off", "f", "false", "n", "no":
			return false, true
		}
		return false, false
	}
	if number, ok := numberValue(value); ok && (number == 0 || number == 1) {
		return number == 1, true
	}
	return false, false
}

// numberValue is a JSON number as a float64, as serde_json's as_f64 reads it.
func numberValue(value any) (float64, bool) {
	switch v := value.(type) {
	case uint64:
		return float64(v), true
	case int64:
		return float64(v), true
	case float64:
		return v, true
	}
	return 0, false
}

// LanguageCode is the language code of a tag (ja-JP is ja), English when it
// names none.
func LanguageCode(tag string) string {
	primary, _, _ := strings.Cut(strings.TrimSpace(tag), "-")
	primary, _, _ = strings.Cut(primary, "_")
	if len(primary) >= 2 && len(primary) <= 3 && !strings.ContainsFunc(primary, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z')
	}) {
		return strings.ToLower(primary)
	}
	return "en"
}

// projectFile is the project's settings in a configuration directory.
const projectFile = "team/project.yml"

// HasProject is whether the configuration directory config holds a project.
// Whatever is in its place, such as a link, is one: reading it says why.
func HasProject(config string) bool {
	info, err := View{config}.Stat(projectFile)
	return err != nil || info != nil
}

// ReadProject is the project of the configuration directory config, which has
// to have one.
func ReadProject(config string) (map[string]any, error) {
	project, err := yamlMappingFile(config, projectFile)
	return project.Plain(), err
}

// invalidContent distinguishes a rejected document from a failed filesystem read.
type invalidContent string

func (e invalidContent) Error() string { return string(e) }

// yamlMappingFile is the YAML mapping in the file name of the configuration
// directory config, its keys in document order.
func yamlMappingFile(config, name string) (Mapping, error) {
	path, err := View{config}.Path(name)
	if err != nil {
		return Mapping{}, WrapFile(filepath.Join(config, name), err)
	}
	data, err := View{config}.area().Read(path)
	if err != nil {
		var pathErr *fs.PathError
		if errors.As(err, &pathErr) && !base.IsManagedLink(err) {
			err = pathErr.Err
		}
		return Mapping{}, WrapFile(path, fmt.Errorf("cannot read configuration: %w", err))
	}
	if !utf8.Valid(data) {
		return Mapping{}, WrapFile(path, invalidContent("cannot read configuration: stream did not contain valid UTF-8"))
	}
	value, err := parseYAMLOrdered(string(data))
	mapping, ok := value.(Mapping)
	if err != nil || !ok {
		return Mapping{}, WrapFile(path, invalidContent("configuration is not a YAML mapping"))
	}
	return mapping, nil
}

// ReadParticipation reads the workspace settings for one member.
func ReadParticipation(config, person string) (Mapping, error) {
	name := "team/members/" + person + "/member.yml"
	file, err := memberFile(config, name, participationFields)
	if err != nil {
		return Mapping{}, err
	}
	if value, found := file.Get("is_active"); found {
		active, ok := laxBool(value)
		if !ok {
			return Mapping{}, WrapFile(filepath.Join(config, name), invalidContent("is_active must be true or false"))
		}
		file.set("is_active", active)
	}
	return file, nil
}

// memberFile is one of a member's two files, holding only the fields it is for.
func memberFile(config, name string, fields []string) (Mapping, error) {
	path := filepath.Join(config, name)
	file, err := yamlMappingFile(config, name)
	if err != nil {
		return Mapping{}, err
	}
	if profile, ok := file.Get("profile"); ok {
		if _, ok := profile.(Mapping); !ok {
			return Mapping{}, WrapFile(path, invalidContent("profile is not a YAML mapping"))
		}
	}
	var misplaced []string
	for _, key := range file.Keys {
		if !slices.Contains(fields, key) {
			misplaced = append(misplaced, key)
		}
	}
	if len(misplaced) > 0 {
		return Mapping{}, WrapFile(path, invalidContent("fields that belong in the other file: "+strings.Join(misplaced, ", ")))
	}
	return file, nil
}

// stringField is the text at key, "" when there is none.
func stringField(file Mapping, key, path string) (string, error) {
	switch value := file.Values[key].(type) {
	case nil:
		if _, found := file.Values[key]; !found {
			return "", nil
		}
	case string:
		return value, nil
	}
	return "", WrapFile(path, fmt.Errorf("%s must be a string", key))
}

// mappingOf is value when it is a mapping, else an empty one.
func mappingOf(value any) Mapping {
	if m, ok := value.(Mapping); ok {
		return m
	}
	return Mapping{Values: map[string]any{}}
}
