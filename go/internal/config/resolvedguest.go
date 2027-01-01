package config

import (
	"errors"
	"io/fs"
	"maps"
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

// configValue is the YAML value of the file at path.
func (r CommandRoots) configValue(path string) (any, error) {
	data, err := r.Read(path)
	if err != nil {
		var pathErr *fs.PathError
		if errors.As(err, &pathErr) && !base.IsManagedLink(err) {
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
func (r CommandRoots) optionalDictionary(path string) (map[string]any, error) {
	if found, err := r.isFile(path); err != nil {
		return nil, WrapFile(path, err)
	} else if !found {
		return map[string]any{}, nil
	}
	value, err := r.configValue(path)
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
// own, else the workspace's, else the templates'; "" for none.
func selectedDefinition(r CommandRoots, person, relative string) (string, error) {
	if err := safeDefinitionPath(relative); err != nil {
		return "", err
	}
	for _, path := range []string{under(r.Config, "team/members/"+person+"/"+relative), under(r.Config, relative), under(r.Templates, relative)} {
		found, err := r.isFile(path)
		if err != nil {
			return "", WrapFile(path, err)
		}
		if found {
			return path, nil
		}
	}
	return "", nil
}

// requiredDefinition is selectedDefinition's file, which there has to be.
func requiredDefinition(r CommandRoots, person, relative string) (string, error) {
	path, err := selectedDefinition(r, person, relative)
	if err == nil && path == "" {
		err = said("Missing configuration " + relative)
	}
	return path, err
}

func optionalDefinition(r CommandRoots, person, relative string) (map[string]any, error) {
	path, err := selectedDefinition(r, person, relative)
	if err != nil {
		return nil, err
	}
	if path == "" {
		return map[string]any{}, nil
	}
	return r.optionalDictionary(path)
}

// slotMapping is the slots of name's mapping for person: the workspace's
// file (else the templates'), with the member's own over it.
func slotMapping(r CommandRoots, person, name string) (map[string]any, error) {
	relative := "intelligences/" + name + "_mapping.yml"
	team := under(r.Config, relative)
	if found, err := r.isFile(team); err != nil {
		return nil, WrapFile(team, err)
	} else if !found {
		team = under(r.Templates, relative)
	}
	result := map[string]any{}
	for _, path := range []string{team, under(r.Config, "team/members/"+person+"/"+relative)} {
		slots, err := r.optionalDictionary(path)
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

// MemberSettings joins identity and participation for a team member.
func (team Team) MemberSettings(root, identityRoot, person string) (map[string]any, error) {
	index := slices.IndexFunc(team.Members, func(m Member) bool { return m.PersonID == person })
	if index < 0 {
		return nil, said("Unknown guest member")
	}
	identity, err := yamlMappingFile(filepath.Join(identityRoot, ".guildbotics", "config"), "team/members/"+person+"/identity.yml")
	if err != nil {
		return nil, err
	}
	participation, recovered := team.recovered[person]
	if !recovered {
		participation, err = yamlMappingFile(root, "team/members/"+person+"/member.yml")
	}
	if err != nil {
		return nil, err
	}
	member := identity.Plain()
	maps.Copy(member, participation.Plain())
	delete(member, "profile")
	member["is_active"] = team.Members[index].IsActive
	return member, nil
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

// CommandCLI returns the adapter and requested model of a command's brain.
// A level can override the model set for every turn of the slot.
func (r CommandRoots) CommandCLI(person, language, command string) (string, string, error) {
	path, err := r.Resolve(command, language, person)
	if err != nil {
		return "", "", err
	}
	decl, err := r.Metadata(path)
	if err != nil {
		return "", "", err
	}
	metadata := decl.Metadata.Plain()
	brains, err := slotMapping(r, person, "brain")
	if err != nil {
		return "", "", err
	}
	slot, _ := textOf(metadata["brain"])
	brain := brains[slot]
	if objectOf(brain)["kind"] != "ai_cli" {
		return "", "", nil
	}
	_, _, definition, err := resolveBrain(r, person, brain)
	if err != nil {
		return "", "", err
	}
	model := objectOf(definition["parameters"])["model"]
	level, _ := textOf(metadata["effort"])
	if override, ok := objectOf(objectOf(definition["effort"])[lower(strings.TrimSpace(level))])["model"]; ok {
		model = override
	}
	name, _ := textOf(model)
	return definition["adapter"].(string), name, nil
}

// ResolveGuest is the guest configuration of a run of person, conforming to
// wire/schema/ResolvedGuest.json without secrets. The member's clones are
// workspace's, wherever r read its configuration.
func ResolveGuest(r CommandRoots, workspace, identityRoot, person string) (wire.ResolvedGuestJson, error) {
	team, err := LoadTeam(r.Config, identityRoot)
	if err != nil {
		return wire.ResolvedGuestJson{}, err
	}
	return team.ResolveGuest(r, workspace, identityRoot, person)
}

// ResolveGuest uses the team read from this run's copy of the configuration.
func (team Team) ResolveGuest(r CommandRoots, workspace, identityRoot, person string) (wire.ResolvedGuestJson, error) {
	member, err := team.MemberSettings(r.Config, identityRoot, person)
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
		if err := r.guestInventory(directory, team.Language, names); err != nil {
			return wire.ResolvedGuestJson{}, err
		}
	}
	for name := range names {
		path, err := r.Resolve(name, team.Language, person)
		if err != nil && !notFound(err) {
			return wire.ResolvedGuestJson{}, err
		}
		if err == nil {
			resolved.Commands[name] = path
		}
	}
	project, err := ReadProject(r.Config)
	if err != nil {
		return wire.ResolvedGuestJson{}, err
	}
	if resolved.Member, err = rawMembers[wire.ResolvedGuestJsonMember](member); err != nil {
		return wire.ResolvedGuestJson{}, err
	}
	if resolved.Project, err = rawMembers[wire.ResolvedGuestJsonProject](project); err != nil {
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
		path, err := requiredDefinition(r, person, "intelligences/"+relative)
		if err != nil {
			return "", "", nil, err
		}
		read, err := r.configValue(path)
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
				dictionary, err := optionalDefinition(r, person, relativeDefault)
				if err != nil {
					return "", "", nil, err
				}
				if effort := dictionary["effort"]; truthy(effort) {
					inherited = effort
				}
			}
			definition["effort"] = inherited
			if packaged := under(r.Templates, relativeDefault); inherited == nil {
				dictionary, err := r.optionalDictionary(packaged)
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
		path, err := requiredDefinition(r, person, "intelligences/jev.yml")
		if err != nil {
			return "", "", nil, err
		}
		settings, err := r.configValue(path)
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

// guestInventory adds every command name the files under directory run as in
// language, with and without their extension.
func (r CommandRoots) guestInventory(directory, language string, names map[string]bool) error {
	return r.commandFiles(directory, func(relative string) {
		extension, _ := pathExtension(relative)
		if !slices.Contains(commandExtensions, "."+extension) {
			return
		}
		if name, ok := logicalName(relative, language); ok {
			names[name] = true
			names[name+"."+extension] = true
		}
	})
}
