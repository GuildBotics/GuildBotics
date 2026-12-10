package commands

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// memberRoles are the roles member's profile names, each with its id and
// its summary and description: the member's own words where it has them,
// else those the roles of the project's language give, else "".
func memberRoles(r roots, language string, member map[string]any) (map[string]any, error) {
	defaults := map[string]map[string]any{}
	names := []string{"roles/default." + language + ".yml", "roles/default.en.yml", "roles/default.yml"}
	for _, name := range names {
		found := ""
		for _, root := range []string{r.config, r.templates} {
			if info, err := os.Stat(filepath.Join(root, name)); err == nil && info.Mode().IsRegular() {
				found = filepath.Join(root, name)
				break
			}
		}
		if found != "" {
			if err := addRoles(found, defaults); err != nil {
				return nil, err
			}
			break
		}
	}
	// Further roles come from one roles directory: the workspace's, if it
	// has one.
	directory := filepath.Join(r.templates, "roles")
	if info, err := os.Stat(filepath.Join(r.config, "roles")); err == nil && info.IsDir() {
		directory = filepath.Join(r.config, "roles")
	}
	if info, err := os.Stat(directory); err == nil && info.IsDir() {
		entries, err := os.ReadDir(directory)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			name := entry.Name()
			if entry.Type().IsRegular() && !strings.HasPrefix(name, "default.") && strings.HasSuffix(name, "."+language+".yml") {
				if err := addRoles(filepath.Join(directory, name), defaults); err != nil {
					return nil, err
				}
			}
		}
	}
	roles := map[string]any{}
	profile, _ := member["profile"].(map[string]any)
	declared, _ := profile["roles"].(map[string]any)
	for _, name := range slices.Sorted(maps.Keys(declared)) {
		overlay, _ := declared[name].(map[string]any)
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
	return roles, nil
}

// addRoles adds the summaries and descriptions the roles file at path
// gives.
func addRoles(path string, roles map[string]map[string]any) error {
	text, err := os.ReadFile(path)
	if err != nil {
		return &configError{path, err}
	}
	value, err := yamlValue(text)
	if err != nil {
		return &configError{path, commandProblem("Invalid configuration YAML")}
	}
	file, _ := value.(map[string]any)
	declared, _ := file["roles"].(map[string]any)
	for name, role := range declared {
		if roles[name] == nil {
			roles[name] = map[string]any{}
		}
		fields, _ := role.(map[string]any)
		for _, field := range []string{"summary", "description"} {
			if text, _ := fields[field].(string); text != "" {
				roles[name][field] = text
			}
		}
	}
	return nil
}
