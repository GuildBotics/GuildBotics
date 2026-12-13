package setup

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
)

const ProjectFile = "team/project.yml"

var projectFiles = []string{ProjectFile, "intelligences/model_mapping.yml", "intelligences/cli_agent_mapping.yml"}

type Refusal struct {
	Code, Key string
	Params    []string
}

func (e *Refusal) Error() string { return e.Code }

type InvalidInput struct{ Reason string }

func (e *InvalidInput) Error() string { return e.Reason }

type SecretsUnavailable struct{ Err error }

func (e *SecretsUnavailable) Error() string { return e.Err.Error() }
func (e *SecretsUnavailable) Unwrap() error { return e.Err }

type Setup struct {
	Repository *config.Repository
	Templates  string
	Device     config.DeviceKey
}

type ProjectForm struct {
	Language    *string                   `json:"language,omitzero"`
	Description string                    `json:"description,omitzero"`
	Model       string                    `json:"llm_api_type,omitzero"`
	CLI         string                    `json:"cli_agent,omitzero"`
	Keys        map[string]string         `json:"provider_api_keys,omitzero"`
	Services    map[string]map[string]any `json:"services,omitzero"`
}

func (s Setup) ReadProject() (map[string]any, error) {
	view := s.Repository.View()
	files := make([]map[string]any, len(projectFiles))
	revisions := config.Revisions{}
	for i, path := range projectFiles {
		snap, err := view.ReadConfig(path)
		if err != nil {
			return nil, err
		}
		revisions[path] = ""
		switch {
		case snap != nil:
			revisions[path] = snap.BlobID
			files[i], err = strictMapping(snap)
		case i == 0:
			return nil, &Refusal{Code: "project_not_found"}
		default:
			files[i], err = readTemplate(s.Templates, path)
		}
		if err != nil {
			return nil, err
		}
	}
	project := files[0]
	services := map[string]any{}
	for kind, value := range mappingValue(project["services"]) {
		if service, ok := value.(map[string]any); ok {
			service["name"] = strings.ToLower(textAt(service, "name", ""))
			services[kind] = service
		}
	}
	keys, err := s.Repository.Secrets(config.WorkspaceScope, s.Device).Values()
	if err != nil {
		return nil, &SecretsUnavailable{err}
	}
	present := map[string]bool{}
	for provider, key := range s.providerKeys(view) {
		present[provider] = keys[key] != ""
	}
	lang := textAt(project, "language", "")
	if lang == "" {
		lang = "en"
	}
	return map[string]any{
		"language": lang, "description": textAt(project, "description", ""),
		"llm_api_type": selectionName(files[1], ""), "cli_agent": selectionName(files[2], "cli_agents"),
		"services": services, "provider_api_keys": present, "revisions": revisions,
	}, nil
}

func textAt(data map[string]any, key, fallback string) string {
	if value, ok := data[key]; ok {
		return configText(value)
	}
	return fallback
}

func configText(value any) string {
	if value == nil {
		return ""
	}
	return pythonText(value)
}

func selectionName(mapping map[string]any, family string) string {
	parts := strings.Split(pythonTextAt(mapping, "default", ""), "/")
	if len(parts) >= 3 && (family == "" || parts[0] == family) {
		return parts[1]
	}
	return ""
}

func strictMapping(snapshot *config.Snapshot) (map[string]any, error) {
	if snapshot == nil {
		return map[string]any{}, nil
	}
	value, err := snapshot.Value()
	if err != nil {
		return nil, err
	}
	if value == nil {
		return map[string]any{}, nil
	}
	m, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: not a YAML mapping", snapshot.Path)
	}
	return m, nil
}

func (f ProjectForm) CheckedServices() (map[string]any, error) {
	if f.Language == nil {
		return nil, &InvalidInput{"language is required"}
	}
	lang := strings.TrimSpace(*f.Language)
	if lang != "en" && lang != "ja" {
		return nil, &InvalidInput{"language must be one of: en, ja"}
	}
	for _, token := range []string{f.Model, f.CLI} {
		token = strings.TrimSpace(token)
		if strings.ContainsFunc(token, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_')
		}) {
			return nil, &InvalidInput{"invalid selection: " + token}
		}
	}
	services := map[string]any{}
	for kind, form := range f.Services {
		named := strings.TrimSpace(textAt(form, "name", ""))
		name := strings.ToLower(named)
		switch kind {
		case "ticket_service", "code_hosting_service":
			if name != "branvil" {
				return nil, &InvalidInput{fmt.Sprintf("'%s' provides no %s", named, kind)}
			}
		case "chat_service":
			if name != "slack" && name != "local" {
				return nil, &InvalidInput{fmt.Sprintf("'%s' provides no %s", named, kind)}
			}
		default:
			return nil, &InvalidInput{"unknown service kind: " + kind}
		}
		item := map[string]any{"name": name}
		for key, value := range form {
			if key == "name" {
				continue
			}
			switch {
			case name == "local":
				item[key] = trimmedValue(value)
			case name == "slack" && key == "base_url":
				if value == nil {
					continue
				}
				address, ok := value.(string)
				if !ok {
					return nil, &InvalidInput{"base_url must be a string"}
				}
				item[key] = strings.TrimSpace(address)
			default:
				return nil, &InvalidInput{"unknown service field"}
			}
		}
		services[kind] = item
	}
	return services, nil
}

func trimmedValue(value any) any {
	switch v := value.(type) {
	case string:
		return strings.TrimSpace(v)
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, item := range v {
			out[k] = trimmedValue(item)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = trimmedValue(item)
		}
		return out
	default:
		return value
	}
}

func (s Setup) providerKeys(view config.View) map[string]string {
	keys := map[string]string{}
	models, err := view.Path("intelligences/models")
	if err != nil {
		models = ""
	}
	for _, root := range []string{filepath.Join(s.Templates, "intelligences", "models"), models} {
		dirs, _ := os.ReadDir(root)
		for _, entry := range dirs {
			name := entry.Name()
			data, err := readTemplate(root, name+"/default.yml")
			if err != nil || len(data) == 0 {
				continue
			}
			if key := pythonTextAt(data, "api_key_env", ""); key != "" {
				keys[name] = key
			} else {
				delete(keys, name)
			}
		}
	}
	return keys
}

func (s Setup) SaveProject(form ProjectForm, expected config.Revisions, initialize bool) (config.Revisions, error) {
	return s.Repository.Write(expected, nil, func(view config.View, w *base.Writer) error {
		services, err := form.CheckedServices()
		if err != nil {
			return err
		}
		lang := strings.TrimSpace(*form.Language)
		files := make([]map[string]any, len(projectFiles))
		for i, path := range projectFiles {
			snapshot, err := view.ReadConfig(path)
			if err != nil {
				return err
			}
			if i > 0 && (initialize || snapshot == nil) {
				files[i], err = readTemplate(s.Templates, path)
			} else if initialize {
				files[i] = map[string]any{}
			} else {
				files[i], err = strictMapping(snapshot)
			}
			if err != nil {
				return err
			}
			if files[i] == nil {
				files[i] = map[string]any{}
			}
		}
		project := files[0]
		project["language"] = lang
		if description := strings.TrimSpace(form.Description); description != "" {
			project["description"] = description
		} else {
			delete(project, "description")
		}
		if len(services) > 0 {
			project["services"] = services
		} else {
			delete(project, "services")
		}
		if choice := strings.TrimSpace(form.Model); choice != "" {
			files[1]["default"] = pythonTextAt(files[1], choice, "")
			if files[1]["default"] == "" {
				files[1]["default"] = "models/" + choice + "/default.yml"
			}
		}
		if choice := strings.TrimSpace(form.CLI); choice != "" {
			files[2]["default"] = "cli_agents/" + choice + "/default.yml"
		}
		keys := map[string]string{}
		for provider, key := range s.providerKeys(view) {
			if value := strings.TrimSpace(form.Keys[provider]); value != "" {
				keys[key] = value
			}
		}
		if initialize || len(keys) > 0 {
			err := s.Repository.Secrets(config.WorkspaceScope, s.Device).UpdateWith(w, func(current map[string]string) { maps.Copy(current, keys) })
			if err != nil {
				return &SecretsUnavailable{err}
			}
		}
		if initialize {
			const agents = "intelligences/cli_agents"
			if err := copyTemplates(view, w, filepath.Join(s.Templates, agents), agents, func(rel string) bool {
				return strings.Count(rel, "/") == 1 && strings.HasSuffix(rel, ".yml")
			}); err != nil {
				return err
			}
		}
		for i, name := range projectFiles {
			path, err := view.Path(name)
			if err != nil {
				return err
			}
			if err := w.WriteJSON(path, cleanMapping(files[i])); err != nil {
				return err
			}
		}
		return s.installSamples(view, w, lang)
	}, func(view config.View) (config.Revisions, error) { return view.Revisions(projectFiles...) })
}

func (s Setup) installSamples(view config.View, w *base.Writer, lang string) error {
	const commands = "commands"
	root, err := view.Path(commands)
	if err != nil {
		return err
	}
	anyFile := errors.New("there are commands already")
	err = walkTemplates(root, func(_, _ string) error { return anyFile })
	if errors.Is(err, anyFile) {
		return nil
	}
	if err != nil {
		return err
	}
	source := filepath.Join(s.Templates, "sample_commands", lang)
	if info, err := os.Stat(source); errors.Is(err, fs.ErrNotExist) || err == nil && !info.IsDir() {
		source = filepath.Join(s.Templates, "sample_commands", "en")
	}
	return copyTemplates(view, w, source, commands, func(string) bool { return true })
}

func walkTemplates(root string, visit func(string, string) error) error {
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if path == root && errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if !utf8.ValidString(rel) {
			return errors.New("non UTF-8 template path")
		}
		return visit(path, filepath.ToSlash(rel))
	})
}

func copyTemplates(view config.View, w *base.Writer, source, prefix string, include func(string) bool) error {
	return walkTemplates(source, func(path, rel string) error {
		if !include(rel) {
			return nil
		}
		target, err := view.Path(prefix + "/" + rel)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.HasSuffix(rel, ".sh") {
			return w.WriteMode(target, data, 0o755)
		}
		return w.WriteBytes(target, data)
	})
}

func (s Setup) SetDefaultPerson(id string) (config.Revisions, error) {
	return s.Repository.Write(nil, nil, func(view config.View, w *base.Writer) error {
		if id != "" {
			member, err := view.ReadConfig(memberPath(id, "member"))
			if err != nil {
				return err
			}
			if member == nil {
				return personNotFound()
			}
			identity, err := readView(s.Repository.IdentityView(), memberPath(id, "identity"))
			if err != nil {
				return err
			}
			if textAt(identity, "person_type", "") == "human" {
				return &Refusal{Code: "person_not_executable", Key: "setup.person_not_executable"}
			}
		}
		return writeDefault(view, w, id)
	}, func(view config.View) (config.Revisions, error) { return view.Revisions(projectFiles...) })
}

func writeDefault(view config.View, w *base.Writer, id string) error {
	snapshot, err := view.ReadConfig(ProjectFile)
	if err != nil {
		return err
	}
	project, err := strictMapping(snapshot)
	if err != nil {
		return err
	}
	if textAt(project, "default_person_id", "") == id {
		return nil
	}
	if id == "" {
		delete(project, "default_person_id")
	} else {
		project["default_person_id"] = id
	}
	path, err := view.Path(ProjectFile)
	if err != nil {
		return err
	}
	return w.WriteJSON(path, cleanMapping(project))
}

// SlackAddress reads the service's override. A damaged project must never
// cause a probe with its tokens to fall back to Slack's public endpoint.
func (s Setup) SlackAddress() (string, error) {
	view := s.Repository.View()
	path, err := view.Path(ProjectFile)
	if err != nil {
		return "", err
	}
	snapshot, err := view.ReadConfig(ProjectFile)
	if err == nil {
		var project map[string]any
		project, err = strictMapping(snapshot)
		if err == nil {
			return textAt(mappingValue(mappingValue(project["services"])["chat_service"]), "base_url", ""), nil
		}
	}
	return "", &config.FileError{Path: path, Err: err}
}
