package setup

import (
	"cmp"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
)

const (
	// IntelligenceRoot is the team's shared intelligence settings directory.
	IntelligenceRoot = "intelligences"
)

const (
	modelMapping = "model_mapping.yml"
	cliMapping   = "cli_agent_mapping.yml"
	brainMapping = "brain_mapping.yml"
)

// IntelligenceConfig edits team settings and member overrides in the shared
// configuration repository.
type IntelligenceConfig struct {
	Repository *config.Repository
	Templates  string
}

// IntelligenceUpdate carries the changed sections of an editor save.
type IntelligenceUpdate struct {
	Person       *string           `json:"person_id"`
	Inherit      bool              `json:"inherit_team_defaults,omitzero"`
	ModelMapping map[string]string `json:"model_mapping,omitzero"`
	CLIMapping   map[string]string `json:"cli_agent_mapping,omitzero"`
	Models       []Definition      `json:"models,omitzero"`
	CLI          []Definition      `json:"cli_agents,omitzero"`
	Brains       []Brain           `json:"brain_mapping,omitzero"`
	Environment  map[string]any    `json:"agent_environment,omitzero"`
}

// Definition is a saved model or CLI tool and its editable overrides.
type Definition struct {
	Path       string         `json:"path"`
	Provider   *string        `json:"provider"`
	Name       *string        `json:"name"`
	ModelClass string         `json:"model_class,omitzero"`
	Parameters map[string]any `json:"parameters,omitzero"`
	Effort     any            `json:"effort,omitzero"`
}

// Brain is a feature's choice of engine and target slot.
type Brain struct {
	Name   string `json:"name"`
	Engine string `json:"engine"`
	Target string `json:"target"`
}

// Change describes one file a save updated or removed.
type Change struct {
	Path   string `json:"path"`
	Action string `json:"action"`
}

// InvalidIntelligence is a setting the editor cannot save or read.
type InvalidIntelligence struct{ Code, Detail string }

func (e *InvalidIntelligence) Error() string { return e.Detail }

func invalidSetting(detail string) error {
	return &InvalidIntelligence{Code: "validation_error", Detail: detail}
}

func scope(person *string) string {
	if person == nil {
		return IntelligenceRoot
	}
	return "team/members/" + *person + "/" + IntelligenceRoot
}

func validPerson(person *string) bool {
	return person == nil || config.ValidPersonID(*person)
}

func mappingValue(value any) map[string]any {
	m, ok := value.(map[string]any)
	if !ok {
		return map[string]any{}
	}
	return m
}

func readView(view config.View, name string) (map[string]any, error) {
	file, err := view.ReadConfig(name)
	if err != nil || file == nil {
		return map[string]any{}, err
	}
	value, err := file.Value()
	return mappingValue(value), err
}

func readTemplate(root, name string) (map[string]any, error) {
	if !fs.ValidPath(name) || strings.ContainsAny(name, "\\:") {
		return nil, invalidSetting("Invalid definition path.")
	}
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]any{}, nil
	}
	if err != nil {
		return nil, err
	}
	value, err := config.ParseYAML(string(data))
	return mappingValue(value), err
}

func (c IntelligenceConfig) definition(view config.View, person *string, name string) (map[string]any, error) {
	prefixes := []string{IntelligenceRoot}
	if person != nil {
		prefixes = append([]string{scope(person)}, prefixes...)
	}
	for _, prefix := range prefixes {
		data, err := readView(view, prefix+"/"+name)
		if err != nil || len(data) > 0 {
			return data, err
		}
	}
	return readTemplate(c.Templates, IntelligenceRoot+"/"+name)
}

func (c IntelligenceConfig) slots(view config.View, person *string, name string) (config.Mapping, error) {
	read := func(prefix string) (config.Mapping, error) {
		file, err := view.ReadConfig(prefix + "/" + name)
		if err != nil || file == nil {
			return config.Mapping{}, err
		}
		return config.ParseMapping(file.Content)
	}
	data, err := read(IntelligenceRoot)
	if err != nil {
		return config.Mapping{}, err
	}
	if len(data.Keys) == 0 {
		text, err := os.ReadFile(filepath.Join(c.Templates, IntelligenceRoot, name))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return config.Mapping{}, err
		}
		data, err = config.ParseMapping(string(text))
		if err != nil {
			return config.Mapping{}, err
		}
	}
	slots := config.Mapping{Keys: data.Keys, Values: data.Plain()}
	if person != nil {
		override, err := read(scope(person))
		if err != nil {
			return config.Mapping{}, err
		}
		for _, key := range override.Keys {
			if _, present := slots.Values[key]; !present {
				slots.Keys = append(slots.Keys, key)
			}
		}
		maps.Copy(slots.Values, override.Plain())
	}
	if name != brainMapping {
		for slot, relative := range slots.Values {
			slots.Values[slot] = pythonText(relative)
		}
	}
	if name == cliMapping {
		if err := validateCLIMapping(slots.Values); err != nil {
			return config.Mapping{}, err
		}
	}
	return slots, nil
}

func pythonTextAt(data map[string]any, key, fallback string) string {
	if value, ok := data[key]; ok {
		return pythonText(value)
	}
	return fallback
}

func pythonText(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case nil:
		return "None"
	case bool:
		if v {
			return "True"
		}
		return "False"
	default:
		encoded, _ := json.Marshal(v, json.Deterministic(true))
		return string(encoded)
	}
}

func validateCLIMapping(m map[string]any) error {
	for _, name := range slices.Sorted(maps.Keys(m)) {
		relative := pythonText(m[name])
		parts := strings.Split(relative, "/")
		if len(parts) < 3 || parts[0] != "cli_agents" || !slices.Contains([]string{"codex", "claude", "grok"}, parts[1]) ||
			!fs.ValidPath(relative) || strings.ContainsAny(relative, "\\:") {
			return &InvalidIntelligence{"unknown_cli_agent", fmt.Sprintf("AI CLI tool slot '%s': '%s' does not name a supported AI CLI tool (supported: codex, claude, grok)", name, relative)}
		}
	}
	return nil
}

func family(relative string, cli bool) (string, string) {
	parts := strings.Split(relative, "/")
	provider := ""
	if len(parts) > 1 {
		provider = parts[1]
	}
	group := "models"
	if cli {
		group = "cli_agents"
	}
	return provider, path.Join(group, provider, "default.yml")
}

func (c IntelligenceConfig) defaultLayers(view config.View, person *string, name string) ([]map[string]any, error) {
	effective, err := c.definition(view, person, name)
	if err != nil {
		return nil, err
	}
	bundled, err := readTemplate(c.Templates, IntelligenceRoot+"/"+name)
	return []map[string]any{effective, bundled}, err
}

func present(value any) bool {
	switch x := value.(type) {
	case nil:
		return false
	case string:
		return x != ""
	case map[string]any:
		return len(x) != 0
	case []any:
		return len(x) != 0
	}
	return true
}

func firstValue(layers []map[string]any, key string) any {
	for _, layer := range layers {
		if value := layer[key]; present(value) {
			return value
		}
	}
	return nil
}

func (c IntelligenceConfig) definitions(view config.View, person *string, mapping config.Mapping, cli bool) ([]map[string]any, error) {
	seen := map[string]bool{}
	rows := []map[string]any{}
	for _, key := range mapping.Keys {
		relative := pythonText(mapping.Values[key])
		if seen[relative] || !cli && !strings.HasPrefix(relative, "models/") {
			continue
		}
		seen[relative] = true
		data, err := c.definition(view, person, relative)
		if err != nil {
			return nil, err
		}
		provider, defaultName := family(relative, cli)
		defaults, err := c.defaultLayers(view, person, defaultName)
		if err != nil {
			return nil, err
		}
		inherited := firstValue(defaults, "effort")
		fields := defaults
		if cli {
			fields = append([]map[string]any{data}, defaults...)
		}
		descriptors, err := effortFields(firstValue(fields, "effort_fields"))
		if err != nil {
			return nil, err
		}
		effort, err := effortOverlay(data["effort"])
		if err != nil {
			return nil, err
		}
		row := map[string]any{
			"path": relative, "parameters": mappingValue(data["parameters"]),
			"effort": effort, "inherited_effort": mappingValue(inherited), "effort_fields": descriptors,
		}
		if cli {
			supported := true
			for _, layer := range []map[string]any{data, defaults[0]} {
				if val, ok := layer["effort_supported"]; ok {
					supported = present(val) && val != false && val != float64(0)
					break
				}
			}
			row["name"], row["effort_supported"] = provider, supported
		} else {
			row["provider"], row["model_class"] = provider, pythonTextAt(data, "model_class", "")
		}
		rows = append(rows, row)
	}
	return rows, nil
}

var kinds = map[string]string{"llm": "model", "cli": "ai_cli", "jev": "jev"}
var brainClasses = map[string]string{
	"llm": "guildbotics.intelligences.brains.agno_agent.AgnoAgentDefaultBrain",
	"cli": "guildbotics.guest.cli_agent.CliAgentBrain",
	"jev": "guildbotics.intelligences.brains.jev.JevBrain",
}

func slotFor(engine string) string {
	if engine == "cli" {
		return "cli_agent"
	}
	return "model"
}

// Read answers the editor, including the inherited slots and the revisions
// its next save may compare.
func (c IntelligenceConfig) Read(person *string) (map[string]any, error) {
	if !validPerson(person) {
		return nil, invalidSetting("Invalid person_id.")
	}
	view := c.Repository.View()
	revisions, err := c.Repository.TreeRevisions(scope(person))
	if err != nil {
		return nil, err
	}
	return c.read(view, person, revisions)
}

func (c IntelligenceConfig) read(view config.View, person *string, revisions config.Revisions) (map[string]any, error) {
	root, err := view.Path(IntelligenceRoot)
	if err != nil {
		return nil, err
	}
	own, err := view.Path(scope(person))
	if err != nil {
		return nil, err
	}
	_, err = os.Stat(own)
	answer := map[string]any{
		"config_dir": filepath.Dir(root), "revisions": revisions, "person_id": person,
		"inherited": person != nil && errors.Is(err, fs.ErrNotExist),
	}
	for _, section := range []struct{ file, mapping, inherited, definitions string }{
		{modelMapping, "model_mapping", "inherited_model_slots", "models"},
		{cliMapping, "cli_agent_mapping", "inherited_cli_slots", "cli_agents"},
		{brainMapping, "brain_mapping", "inherited_brain_features", ""},
	} {
		slots, err := c.slots(view, person, section.file)
		if err != nil {
			return nil, err
		}
		inherited := []string{}
		if person != nil {
			team, err := c.slots(view, nil, section.file)
			if err != nil {
				return nil, err
			}
			inherited = append(inherited, team.Keys...)
		}
		answer[section.inherited] = inherited
		if section.definitions != "" {
			answer[section.mapping] = slots.Values
			defs, err := c.definitions(view, person, slots, section.file == cliMapping)
			if err != nil {
				return nil, err
			}
			answer[section.definitions] = defs
			continue
		}
		brains := []map[string]string{}
		for _, feature := range slots.Keys {
			data, ok := slots.Values[feature].(map[string]any)
			if !ok {
				continue
			}
			engine := ""
			for name, kind := range kinds {
				if kind == data["kind"] {
					engine = name
				}
			}
			if engine == "" {
				return nil, invalidSetting("Unsupported brain kind for " + feature)
			}
			brains = append(brains, map[string]string{"name": feature, "brain_class": brainClasses[engine],
				"engine": engine, "target": pythonTextAt(data, slotFor(engine), "default")})
		}
		answer[section.mapping] = brains
	}
	return answer, nil
}

// Save validates all proposed sections before applying them under the
// repository's revision comparison and shared-write boundary.
func (c IntelligenceConfig) Save(u IntelligenceUpdate, expected config.Revisions, validate func(*IntelligenceUpdate) error) ([]Change, config.Revisions, error) {
	if !validPerson(u.Person) {
		return nil, nil, invalidSetting("Invalid person_id.")
	}
	prefix := scope(u.Person)
	changes := []Change{}
	revisions, err := c.Repository.Write(expected, nil, func(view config.View, writer *base.Writer) error {
		if err := validate(&u); err != nil {
			return err
		}
		if u.Person != nil {
			if err := refuseShared(view, *u.Person, u.Inherit); err != nil {
				return err
			}
		}
		dir, err := view.Path(prefix)
		if err != nil {
			return err
		}
		if u.Person != nil && u.Inherit {
			if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
				if err := writer.RemoveTree(dir); err != nil {
					return err
				}
			}
			changes = append(changes, Change{dir, "delete"})
			return nil
		}
		return c.save(view, writer, prefix, &u, &changes)
	}, func(view config.View) (config.Revisions, error) { return view.TreeRevisions(prefix) })
	return changes, revisions, err
}

// refuseShared refuses to change a member's settings where links or mounts
// make them the team's or another member's too, or others read theirs by way
// of the member's, wherever that ends. A save writes through the
// links to directories; a return to the team's settings only removes links,
// so it needs just the member's own directories to be the member's.
func refuseShared(view config.View, person string, inherit bool) error {
	changed := scope(&person)
	if inherit {
		changed = membersDir + "/" + person
	}
	own, _, err := view.Places(changed, !inherit)
	if err != nil {
		return err
	}
	check := func(other string, follow bool) error {
		places, through, err := view.Places(other, follow)
		if err != nil {
			return err
		}
		for dir, isDir := range own {
			if !isDir {
				continue
			}
			shared := func(place string) bool { return base.PathWithin(place, dir) || base.PathWithin(dir, place) }
			passed := func(directory string) bool { return base.PathWithin(directory, dir) }
			if slices.ContainsFunc(slices.Collect(maps.Keys(places)), shared) ||
				slices.ContainsFunc(slices.Collect(maps.Keys(through)), passed) {
				return &Refusal{Code: "intelligences_shared", Params: []string{"person_id", person, "path", "config/" + other}}
			}
		}
		return nil
	}
	if err := check(IntelligenceRoot, true); err != nil {
		return err
	}
	members, err := memberEntries(view)
	if err != nil {
		return err
	}
	for _, member := range members {
		id := member.Name()
		if id == person {
			continue
		}
		if err := errors.Join(check(membersDir+"/"+id, false), check(scope(&id), true)); err != nil {
			return err
		}
	}
	return nil
}

type fileUpdate struct {
	name   string
	value  map[string]any
	remove bool
}

func (c IntelligenceConfig) save(view config.View, writer *base.Writer, prefix string, u *IntelligenceUpdate, changes *[]Change) error {
	if u.Person != nil {
		if _, err := c.read(view, nil, nil); err != nil {
			return err
		}
	}
	files := []fileUpdate{}
	brainSettings, err := brainUpdate(u.Brains)
	if err != nil {
		return err
	}
	for _, f := range []fileUpdate{{modelMapping, stringValues(u.ModelMapping), false},
		{cliMapping, stringValues(u.CLIMapping), false}, {brainMapping, brainSettings, false}} {
		if f.value == nil {
			continue
		}
		if f.name == cliMapping {
			if err := validateCLIMapping(f.value); err != nil {
				return err
			}
		}
		if u.Person != nil {
			team, err := c.slots(view, nil, f.name)
			if err != nil {
				return err
			}
			maps.DeleteFunc(f.value, func(key string, value any) bool { return reflect.DeepEqual(team.Values[key], value) })
			f.remove = len(f.value) == 0
		}
		f.name = prefix + "/" + f.name
		files = append(files, f)
	}
	for _, section := range []struct {
		group string
		items []Definition
		cli   bool
	}{{"models", u.Models, false}, {"cli_agents", u.CLI, true}} {
		if section.items == nil {
			continue
		}
		kept := map[string]bool{}
		for _, def := range section.items {
			if !section.cli && def.Provider == nil || section.cli && def.Name == nil {
				return invalidSetting("A definition needs its provider or tool name.")
			}
			if !strings.HasPrefix(def.Path, section.group+"/") {
				if section.cli {
					return invalidSetting("Invalid CLI definition path.")
				}
				continue
			}
			name := prefix + "/" + def.Path
			written, err := placeOf(view, name)
			if err != nil {
				return err
			}
			data, err := c.definitionUpdate(view, u.Person, def, section.cli)
			if err != nil {
				return err
			}
			if data != nil {
				kept[written] = true
				files = append(files, fileUpdate{name, data, false})
			}
		}
		if u.Person != nil {
			dir := prefix + "/" + section.group
			revisions, err := view.TreeRevisions(dir)
			if err != nil {
				return err
			}
			for _, key := range slices.Sorted(maps.Keys(revisions)) {
				name := strings.TrimPrefix(key, "config/")
				if !strings.HasSuffix(name, ".yml") {
					continue
				}
				if held, err := placeOf(view, name); err != nil {
					return err
				} else if !kept[held] {
					files = append(files, fileUpdate{name: name, remove: true})
				}
			}
		}
	}
	if u.Person == nil && u.Environment != nil {
		files = append(files, fileUpdate{config.AgentEnvironmentPath, u.Environment, false})
	}
	for _, f := range files {
		file, err := view.Path(f.name)
		if err != nil {
			return err
		}
		if f.remove {
			if _, err := os.Lstat(file); errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err := writer.Delete(file); err != nil {
				return err
			}
			*changes = append(*changes, Change{file, "delete"})
		} else {
			if err := writer.WriteJSON(file, cleanMapping(f.value)); err != nil {
				return err
			}
			*changes = append(*changes, Change{file, "update"})
		}
	}
	if u.Person != nil {
		root, err := view.Path(prefix)
		if err != nil {
			return err
		}
		if err := removeEmptyDirectories(root); err != nil {
			return err
		}
	}
	return nil
}

// placeOf is the config file name where a write puts it or a removal takes it
// from: its directory's links resolved, its own not. Two names of one file
// have one place.
func placeOf(view config.View, name string) (string, error) {
	file, err := view.Path(name)
	if err != nil {
		return "", err
	}
	dir, err := base.ResolvedPath(filepath.Dir(file))
	return filepath.Join(dir, filepath.Base(file)), err
}

func removeEmptyDirectories(root string) error {
	info, err := os.Lstat(root)
	if errors.Is(err, fs.ErrNotExist) || err == nil && !info.IsDir() {
		return nil
	}
	if err != nil {
		return err
	}
	items, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, item := range items {
		if item.IsDir() {
			if err := removeEmptyDirectories(filepath.Join(root, item.Name())); err != nil {
				return err
			}
		}
	}
	items, err = os.ReadDir(root)
	if err == nil && len(items) == 0 {
		return os.Remove(root)
	}
	return err
}

func stringValues(values map[string]string) map[string]any {
	if values == nil {
		return nil
	}
	result := make(map[string]any, len(values))
	for name, value := range values {
		result[name] = value
	}
	return result
}

func brainUpdate(brains []Brain) (map[string]any, error) {
	if brains == nil {
		return nil, nil
	}
	out := map[string]any{}
	for _, brain := range brains {
		kind, allowed := kinds[brain.Engine]
		if !allowed {
			return nil, invalidSetting("Invalid brain engine.")
		}
		var problem string
		switch {
		case brain.Engine == "cli" && brain.Name == "chat_decision":
			problem = "AI CLI is not supported for chat_decision"
		case brain.Engine == "jev" && brain.Name != "chat_decision":
			problem = "Jev is only supported for chat_decision"
		case brain.Engine == "jev" && brain.Target != "jev-latest":
			problem = "Unsupported Jev model"
		}
		if problem != "" {
			return nil, &InvalidIntelligence{"invalid_decision", problem}
		}
		out[brain.Name] = map[string]any{"kind": kind, slotFor(brain.Engine): brain.Target}
	}
	return out, nil
}

func (c IntelligenceConfig) definitionUpdate(view config.View, person *string, def Definition, cli bool) (map[string]any, error) {
	effort, err := effortOverlay(def.Effort)
	if err != nil {
		return nil, err
	}
	parameters := mappingValue(def.Parameters)
	provider, fallback := family(def.Path, cli)
	defaults, err := c.defaultLayers(view, person, fallback)
	if err != nil {
		return nil, err
	}
	data, err := c.definition(view, person, def.Path)
	if err != nil {
		return nil, err
	}
	layers := defaults
	if cli {
		layers = append([]map[string]any{data}, layers...)
	}
	fields, err := effortFields(firstValue(layers, "effort_fields"))
	if err != nil {
		return nil, err
	}
	if person == nil {
		if err := checkEffort(provider, fields, effort, parameters); err != nil {
			return nil, err
		}
	}
	if cli {
		data = map[string]any{}
	} else {
		inherited := mappingValue(data["parameters"])
		for _, field := range fields {
			root, _, _ := strings.Cut(field.Key, ".")
			delete(inherited, root)
		}
		maps.Copy(inherited, parameters)
		parameters = inherited
		data["model_class"] = def.ModelClass
	}
	data["parameters"], data["effort"] = parameters, effort
	if person != nil {
		team, err := c.definition(view, nil, def.Path)
		if err != nil {
			return nil, err
		}
		if pythonText(comparable(data)) == pythonText(comparable(team)) {
			return nil, nil
		}
	}
	return data, nil
}

func comparable(value any) any {
	switch data := value.(type) {
	case map[string]any:
		result := map[string]any{}
		for key, row := range data {
			if key != "effort_fields" && present(row) {
				value := comparable(row)
				if present(value) {
					result[key] = value
				}
			}
		}
		return result
	case []any:
		result := make([]any, len(data))
		for i, row := range data {
			result[i] = comparable(row)
		}
		return result
	}
	return value
}

func cleanMapping(data map[string]any) map[string]any {
	result := map[string]any{}
	for key, value := range data {
		if value != nil && value != "" {
			switch value := value.(type) {
			case map[string]any:
				result[key] = cleanMapping(value)
			default:
				result[key] = value
			}
		}
	}
	return result
}

// Providers reads the model providers advertised by the workspace and the
// packaged catalog, in display order.
func Providers(roots ...string) ([]Provider, error) {
	names := map[string]bool{}
	for _, root := range roots {
		dirs, err := os.ReadDir(root)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, dir := range dirs {
			if info, err := os.Stat(filepath.Join(root, dir.Name(), "default.yml")); err == nil && info.Mode().IsRegular() {
				names[dir.Name()] = true
			}
		}
	}
	result := []Provider{}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		data := map[string]any{}
		for _, root := range roots {
			if read, err := readTemplate(root, name+"/default.yml"); err == nil && len(read) != 0 {
				data = read
				break
			}
		}
		effort, err := effortOverlay(data["effort"])
		if err != nil {
			return nil, err
		}
		fields, err := effortFields(data["effort_fields"])
		if err != nil {
			return nil, err
		}
		label := name
		if present(data["label"]) && data["label"] != false {
			label = pythonText(data["label"])
		}
		order := 1000
		switch v := data["order"].(type) {
		case bool:
			order = 0
			if v {
				order = 1
			}
		case float64:
			order = int(v)
		default:
			if n, err := strconv.Atoi(strings.TrimSpace(pythonText(v))); err == nil {
				order = n
			}
		}
		result = append(result, Provider{name, label, order, pythonTextAt(data, "api_key_env", ""),
			pythonTextAt(data, "model_class", ""), pythonTextAt(mappingValue(data["parameters"]), "id", ""), effort, fields})
	}
	slices.SortFunc(result, func(a, b Provider) int { return cmp.Or(cmp.Compare(a.Order, b.Order), cmp.Compare(a.Name, b.Name)) })
	return result, nil
}

// Provider is a model catalog row for the AI settings editor.
type Provider struct {
	Name       string         `json:"provider"`
	Label      string         `json:"label"`
	Order      int            `json:"order"`
	APIKeyEnv  string         `json:"api_key_env"`
	ModelClass string         `json:"model_class"`
	ModelID    string         `json:"model_id"`
	Effort     map[string]any `json:"effort"`
	Fields     []EffortField  `json:"effort_fields"`
}
