package config

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/wire"
)

// What the Python guest is told of the one command's configuration, resolved
// on the host without its secrets: the member, its brain slots, the commands
// it may run, and where its clones are. Paths are host paths; the
// environment maps them into the microVM.

// guestModels are the inference model classes a model definition may name.
var guestModels = []string{"agno.models.openai.OpenAIChat", "agno.models.anthropic.Claude", "agno.models.google.Gemini"}

// cliAdapters are the adapters an AI CLI definition may name.
var cliAdapters = []string{"codex", "claude", "grok"}

// readConfigValue is the YAML value of the file at path.
func readConfigValue(path string) (any, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		var pathErr *fs.PathError
		if errors.As(err, &pathErr) {
			err = pathErr.Err
		}
		return nil, WrapFile(path, err)
	}
	if !utf8.Valid(data) {
		return nil, WrapFile(path, errors.New("stream did not contain valid UTF-8"))
	}
	value, err := ParseYAML(string(data))
	if err != nil {
		return nil, WrapFile(path, said("Invalid configuration YAML"))
	}
	return value, nil
}

// optionalDictionary is the mapping in the file at path: empty when there is
// no file or it holds no mapping, as the frozen host's _yaml_dict reads it.
func optionalDictionary(path string) (map[string]any, error) {
	if !isFile(path) {
		return map[string]any{}, nil
	}
	value, err := readConfigValue(path)
	if err != nil {
		return nil, err
	}
	return objectOf(value), nil
}

// objectOf is value when it is a mapping, else an empty one.
func objectOf(value any) map[string]any {
	if object, ok := value.(map[string]any); ok {
		return object
	}
	return map[string]any{}
}

// textOf is value when it is text.
func textOf(value any) (string, bool) {
	text, ok := value.(string)
	return text, ok
}

// safeDefinitionPath refuses a definition path that is empty or that leaves
// the directory it is under.
func safeDefinitionPath(relative string) error {
	if _, normal := pathNames(relative); relative == "" || !normal {
		return said("Invalid definition path")
	}
	return nil
}

// selectedDefinition is the file relative names for person: the member's
// own, else the workspace's, else the templates'.
func selectedDefinition(r CommandRoots, person, relative string) (string, error) {
	if err := safeDefinitionPath(relative); err != nil {
		return "", err
	}
	for _, path := range []string{under(r.Config, "team/members/"+person+"/"+relative), under(r.Config, relative), under(r.Templates, relative)} {
		if isFile(path) {
			return path, nil
		}
	}
	return "", said("Missing configuration " + relative)
}

func optionalDefinition(r CommandRoots, person, relative string) (map[string]any, error) {
	if err := safeDefinitionPath(relative); err != nil {
		return nil, err
	}
	path, err := selectedDefinition(r, person, relative)
	if err != nil {
		return map[string]any{}, nil
	}
	return optionalDictionary(path)
}

// slotMapping is the slots of name's mapping for person: the workspace's
// file (else the templates'), with the member's own over it.
func slotMapping(r CommandRoots, person, name string) (map[string]any, error) {
	relative := "intelligences/" + name + "_mapping.yml"
	team := under(r.Config, relative)
	if !isFile(team) {
		team = under(r.Templates, relative)
	}
	result := map[string]any{}
	for _, path := range []string{team, under(r.Config, "team/members/"+person+"/"+relative)} {
		slots, err := optionalDictionary(path)
		if err != nil {
			return nil, err
		}
		maps.Copy(result, slots)
	}
	return result, nil
}

// effortOverlay is the effort levels value declares, by level.
func effortOverlay(value any) (map[string]any, error) {
	if value == nil || value == "" {
		return map[string]any{}, nil
	}
	levels, ok := value.(map[string]any)
	if !ok {
		return nil, said("Effort must be a mapping")
	}
	result := map[string]any{}
	for _, name := range slices.Sorted(maps.Keys(levels)) {
		level := lower(strings.TrimSpace(name))
		if level != "low" && level != "high" {
			return nil, said("Invalid effort level")
		}
		settings, ok := levels[name].(map[string]any)
		if !ok {
			return nil, said("Effort settings must be a mapping")
		}
		result[level] = settings
	}
	return result, nil
}

// MemberSettings joins identity and participation without loading role definitions.
func (team Team) MemberSettings(root, identityRoot, person string) (map[string]any, error) {
	index := slices.IndexFunc(team.Members, func(m Member) bool { return m.PersonID == person })
	if index < 0 {
		return nil, said("Unknown guest member")
	}
	identity, err := readConfigValue(filepath.Join(identityRoot, ".guildbotics", "config", "team", "members", person, "identity.yml"))
	if err != nil {
		return nil, err
	}
	participation, err := readConfigValue(under(root, "team/members/"+person+"/member.yml"))
	if err != nil {
		return nil, err
	}
	member, ok := identity.(map[string]any)
	if !ok {
		return nil, said("Member must be an object")
	}
	joined, ok := participation.(map[string]any)
	if !ok {
		return nil, said("Participation must be an object")
	}
	for key, value := range joined {
		if key != "profile" {
			member[key] = value
			continue
		}
		if _, found := member[key]; !found {
			member[key] = map[string]any{}
		}
		profile, ok := member[key].(map[string]any)
		added, isObject := value.(map[string]any)
		if !ok || !isObject {
			return nil, said("Invalid profile")
		}
		maps.Copy(profile, added)
	}
	member["is_active"] = team.Members[index].IsActive
	return member, nil
}

// GuestMember is the member person as the guest sees it: its identity with
// its participation over it, and its roles with what the role files say of
// them; no command runtime is loaded and no checkout read.
func GuestMember(r CommandRoots, identityRoot, person string) (map[string]any, error) {
	team, err := LoadTeam(r.Config, identityRoot)
	if err != nil {
		return nil, err
	}
	member, err := team.MemberSettings(r.Config, identityRoot, person)
	if err != nil {
		return nil, err
	}
	defaults := map[string]map[string]any{}
	for _, name := range []string{"roles/default." + team.Language + ".yml", "roles/default.en.yml", "roles/default.yml"} {
		found := ""
		for _, root := range []string{r.Config, r.Templates} {
			if path := under(root, name); isFile(path) {
				found = path
				break
			}
		}
		if found != "" {
			if err := addRoleDefaults(found, defaults); err != nil {
				return nil, err
			}
			break
		}
	}
	// Further roles come from the selected roles directory, not both roots.
	directory := under(r.Config, "roles")
	if !isDir(directory) {
		directory = under(r.Templates, "roles")
	}
	if isDir(directory) {
		entries, err := os.ReadDir(directory)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			name := entry.Name()
			if entry.Type().IsRegular() && !strings.HasPrefix(name, "default.") && strings.HasSuffix(name, "."+team.Language+".yml") {
				if err := addRoleDefaults(filepath.Join(directory, name), defaults); err != nil {
					return nil, err
				}
			}
		}
	}
	roles := map[string]any{}
	for name, value := range objectOf(objectOf(member["profile"])["roles"]) {
		overlay := objectOf(value)
		role := maps.Clone(defaults[name])
		if role == nil {
			role = map[string]any{}
		}
		role["id"] = name
		for _, field := range []string{"summary", "description"} {
			if text, _ := overlay[field].(string); text != "" {
				role[field] = text
			}
			if _, set := role[field]; !set {
				role[field] = ""
			}
		}
		roles[name] = role
	}
	member["roles"] = roles
	return member, nil
}

// addRoleDefaults adds the summaries and descriptions the roles file at path
// gives.
func addRoleDefaults(path string, roles map[string]map[string]any) error {
	value, err := readConfigValue(path)
	if err != nil {
		return err
	}
	for name, role := range objectOf(objectOf(value)["roles"]) {
		if roles[name] == nil {
			roles[name] = map[string]any{}
		}
		fields := objectOf(role)
		for _, field := range []string{"summary", "description"} {
			if text, _ := fields[field].(string); text != "" {
				roles[name][field] = text
			}
		}
	}
	return nil
}

// BrainTool is the AI CLI tool the brain slot runs for person: cli is
// whether the slot runs an AI CLI, and tool is its adapter, "" when its CLI
// slot is not mapped. A slot that runs an inference model, or that the
// mapping does not have, runs no AI CLI. Either mapping holding a slot it
// cannot use is an error, as the Python version reads them whole.
func BrainTool(r CommandRoots, person, slot string) (tool string, cli bool, err error) {
	brains, err := slotMapping(r, person, "brain")
	if err != nil {
		return "", false, err
	}
	for _, name := range slices.Sorted(maps.Keys(brains)) {
		config := objectOf(brains[name])
		switch config["kind"] {
		case "model", "jev":
			if _, ok := textOf(config["model"]); !ok {
				return "", false, said("Brain requires model slot")
			}
		case "ai_cli":
			if _, ok := textOf(config["cli_agent"]); !ok {
				return "", false, said("Brain requires cli_agent slot")
			}
		default:
			return "", false, said("Unsupported brain kind")
		}
	}
	slots, err := slotMapping(r, person, "cli_agent")
	if err != nil {
		return "", false, err
	}
	tools := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(slots)) {
		relative, ok := textOf(slots[name])
		if !ok {
			return "", false, said("Invalid CLI definition")
		}
		if err := safeDefinitionPath(relative); err != nil {
			return "", false, err
		}
		parts := strings.Split(relative, "/")
		if len(parts) < 3 || parts[0] != "cli_agents" || !slices.Contains(cliAdapters, parts[1]) {
			return "", false, said("Invalid CLI definition")
		}
		tools[name] = parts[1]
	}
	config, found := brains[slot]
	if !found || objectOf(config)["kind"] != "ai_cli" {
		return "", false, nil
	}
	cliSlot, _ := textOf(objectOf(config)["cli_agent"])
	return tools[cliSlot], true, nil
}

// ResolveGuest is the guest configuration of a run of person, conforming to
// wire/schema/ResolvedGuest.json without secrets. The member's clones are
// workspace's, wherever r read its configuration.
func ResolveGuest(r CommandRoots, workspace, identityRoot, person string) (wire.ResolvedGuestJson, error) {
	team, err := LoadTeam(r.Config, identityRoot)
	if err != nil {
		return wire.ResolvedGuestJson{}, err
	}
	if !slices.ContainsFunc(team.Members, func(m Member) bool { return m.PersonID == person }) {
		return wire.ResolvedGuestJson{}, said("Unknown guest member")
	}
	member, err := GuestMember(r, identityRoot, person)
	if err != nil {
		return wire.ResolvedGuestJson{}, err
	}
	brains, err := slotMapping(r, person, "brain")
	if err != nil {
		return wire.ResolvedGuestJson{}, err
	}
	resolved := wire.ResolvedGuestJson{
		Language: team.Language, Brains: wire.ResolvedGuestJsonBrains{}, Commands: wire.ResolvedGuestJsonCommands{},
		ClonePaths:    wire.ResolvedGuestJsonClonePaths{person: filepath.Join(workspace, ".guildbotics", "local", "clones", person)},
		InferenceKeys: wire.ResolvedGuestJsonInferenceKeys{}, InferenceUrls: wire.ResolvedGuestJsonInferenceUrls{},
	}
	for name, config := range brains {
		kind, slot, definition, err := resolveBrain(r, person, config)
		if err != nil {
			kind, slot, definition = "invalid", name, map[string]any{"error": err.Error()}
		}
		raw, err := rawMembers[wire.ResolvedBrainDefinition](definition)
		if err != nil {
			return wire.ResolvedGuestJson{}, err
		}
		resolved.Brains[name] = wire.ResolvedBrain{Kind: wire.ResolvedBrainKind(kind), Slot: slot, Definition: raw}
	}
	names := map[string]bool{}
	for _, directory := range []string{under(r.Templates, "commands"), under(r.Config, "commands"), under(r.Config, "team/members/"+person+"/commands")} {
		if err := guestInventory(directory, directory, team.Language, names); err != nil {
			return wire.ResolvedGuestJson{}, err
		}
	}
	for name := range names {
		if path, err := r.Resolve(name, team.Language, person); err == nil {
			resolved.Commands[name] = path
		}
	}
	project, err := readConfigValue(under(r.Config, "team/project.yml"))
	if err != nil {
		return wire.ResolvedGuestJson{}, err
	}
	if resolved.Member, err = rawMembers[wire.ResolvedGuestJsonMember](member); err != nil {
		return wire.ResolvedGuestJson{}, err
	}
	if resolved.Project, err = rawMembers[wire.ResolvedGuestJsonProject](objectOf(project)); err != nil {
		return wire.ResolvedGuestJson{}, err
	}
	return resolved, nil
}

// rawMembers is a mapping as the raw JSON of each member.
func rawMembers[M ~map[string]V, V ~[]byte](mapping map[string]any) (M, error) {
	raw := make(M, len(mapping))
	for key, value := range mapping {
		text, err := base.CompactJSON(value)
		if err != nil {
			return nil, err
		}
		raw[key] = V(text)
	}
	return raw, nil
}

// definitionParent is the directory of a definition's relative path, as
// Rust's Path::parent has it: "" for a name alone, none for no name.
func definitionParent(relative string) (string, bool) {
	names, _ := pathNames(relative)
	if len(names) == 0 {
		return "", false
	}
	return strings.Join(names[:len(names)-1], "/"), true
}

// sameDefinitionPath is whether two relative paths have the same names.
func sameDefinitionPath(a, b string) bool {
	namesA, normalA := pathNames(a)
	namesB, normalB := pathNames(b)
	return normalA && normalB && slices.Equal(namesA, namesB) || a == b
}

// joinDefinition is name in the directory parent.
func joinDefinition(parent, name string) string {
	if parent == "" {
		return name
	}
	return parent + "/" + name
}

// resolveBrain is a brain slot's kind, the slot it uses, and the
// definition the guest runs it with, without its secrets.
func resolveBrain(r CommandRoots, person string, value any) (string, string, map[string]any, error) {
	config := objectOf(value)
	kind, ok := textOf(config["kind"])
	if !ok {
		return "", "", nil, said("Brain requires kind")
	}
	switch kind {
	case "model":
		slot, ok := textOf(config["model"])
		if !ok {
			return "", "", nil, said("Brain requires model slot")
		}
		models, err := slotMapping(r, person, "model")
		if err != nil {
			return "", "", nil, err
		}
		relative, ok := textOf(models[slot])
		if !ok {
			return "", "", nil, said("Unknown model slot")
		}
		path, err := selectedDefinition(r, person, "intelligences/"+relative)
		if err != nil {
			return "", "", nil, err
		}
		read, err := readConfigValue(path)
		if err != nil {
			return "", "", nil, err
		}
		definition, isObject := read.(map[string]any)
		if class, _ := textOf(objectOf(read)["model_class"]); !isObject || !slices.Contains(guestModels, class) {
			return "", "", nil, said("Unsupported inference model_class")
		}
		definition["name"] = relative
		if definition["effort"] == nil {
			parent, ok := definitionParent(relative)
			if !ok {
				return "", "", nil, said("Model has no provider")
			}
			fallback := joinDefinition(parent, "default.yml")
			relativeDefault := "intelligences/" + fallback
			var inherited any
			if !sameDefinitionPath(relative, fallback) {
				if path, err := selectedDefinition(r, person, relativeDefault); err == nil {
					dictionary, err := optionalDictionary(path)
					if err != nil {
						return "", "", nil, err
					}
					if effort := dictionary["effort"]; truthy(effort) {
						inherited = effort
					}
				}
			}
			definition["effort"] = inherited
			if packaged := under(r.Templates, relativeDefault); inherited == nil && isFile(packaged) {
				dictionary, err := optionalDictionary(packaged)
				if err != nil {
					return "", "", nil, err
				}
				definition["effort"] = dictionary["effort"]
			}
			if definition["effort"] == nil {
				definition["effort"] = map[string]any{}
			}
		}
		effort, err := effortOverlay(definition["effort"])
		if err != nil {
			return "", "", nil, err
		}
		definition["effort"] = effort
		if definition["parameters"] == nil {
			definition["parameters"] = map[string]any{}
		}
		parameters, ok := definition["parameters"].(map[string]any)
		if !ok {
			return "", "", nil, said("Model parameters must be a mapping")
		}
		// Model schemas hold no secret values; key arguments are the host's.
		delete(definition, "api_key")
		delete(definition, "token")
		for _, key := range []string{"api_key", "token", "api_key_env", "base_url", "client_params"} {
			delete(parameters, key)
		}
		return kind, slot, definition, nil
	case "ai_cli":
		slot, ok := textOf(config["cli_agent"])
		if !ok {
			return "", "", nil, said("Brain requires cli_agent slot")
		}
		tools, err := slotMapping(r, person, "cli_agent")
		if err != nil {
			return "", "", nil, err
		}
		relative, ok := textOf(tools[slot])
		if !ok {
			return "", "", nil, said("Unknown CLI slot")
		}
		definition, err := optionalDefinition(r, person, "intelligences/"+relative)
		if err != nil {
			return "", "", nil, err
		}
		parent, ok := definitionParent(relative)
		if !ok {
			return "", "", nil, said("Invalid CLI definition")
		}
		if fallback := joinDefinition(parent, "default.yml"); !sameDefinitionPath(relative, fallback) {
			inherited, err := optionalDefinition(r, person, "intelligences/"+fallback)
			if err != nil {
				return "", "", nil, err
			}
			maps.Copy(inherited, definition)
			definition = inherited
		}
		parts := strings.Split(relative, "/")
		if len(parts) < 2 {
			return "", "", nil, said("Invalid CLI definition")
		}
		if !slices.Contains(cliAdapters, parts[1]) {
			return "", "", nil, said("Unsupported CLI adapter")
		}
		effort, err := effortOverlay(definition["effort"])
		if err != nil {
			return "", "", nil, err
		}
		return kind, slot, map[string]any{"adapter": parts[1], "parameters": objectOf(definition["parameters"]), "effort": effort}, nil
	case "jev":
		path, err := selectedDefinition(r, person, "intelligences/jev.yml")
		if err != nil {
			return "", "", nil, err
		}
		settings, err := readConfigValue(path)
		if err != nil {
			return "", "", nil, err
		}
		baseURL, ok := textOf(objectOf(settings)["base_url"])
		if !ok {
			return "", "", nil, said("Jev requires base_url")
		}
		if !strings.HasPrefix(baseURL, "https://") && !strings.HasPrefix(baseURL, "http://") {
			return "", "", nil, said("Invalid Jev base_url")
		}
		slot, ok := textOf(config["model"])
		if !ok {
			return "", "", nil, said("Jev requires model")
		}
		return kind, slot, map[string]any{"base_url": baseURL, "api_key_env": "TYPESAFE_API_KEY"}, nil
	}
	return "", "", nil, said("Unsupported brain kind")
}

// guestInventory adds every command name the files under directory, a
// directory under root, run as in language, with and without their
// extension. Links are not followed.
func guestInventory(root, directory, language string, names map[string]bool) error {
	if !exists(directory) {
		return nil
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		path := filepath.Join(directory, entry.Name())
		if entry.IsDir() {
			if err := guestInventory(root, path, language, names); err != nil {
				return err
			}
			continue
		}
		if !entry.Type().IsRegular() {
			continue
		}
		extension, _ := pathExtension(path)
		if !slices.Contains(commandExtensions, "."+extension) {
			continue
		}
		relative, err := relativeTo(path, root)
		if err != nil {
			return err
		}
		relative = relative[:len(relative)-len(extension)-1]
		stem, _ := pathFileName(relative)
		if strings.Contains(stem, ".metadata") {
			continue
		}
		if dot := strings.LastIndexByte(stem, '.'); dot >= 0 {
			if locale := stem[dot+1:]; locale != language && locale != "en" {
				continue
			}
			relative = withFileName(relative, stem[:dot])
		}
		names[relative] = true
		names[relative+"."+extension] = true
	}
	return nil
}
