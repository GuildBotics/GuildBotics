package hubcli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/observability"
)

const workspaceProject = ".guildbotics/config/team/project.yml"

type workspaceMigration struct {
	declarations map[string]map[string]any
	member       config.Resources
	files        []string
	roots        map[string]string
	projects     map[string]map[string]any
}

func planWorkspaceMigration(records dataRoots) (workspaceMigration, error) {
	migration := workspaceMigration{declarations: map[string]map[string]any{}, files: records.Files, roots: map[string]string{}, projects: map[string]map[string]any{}}
	for index, root := range records.Files[1:] {
		declaration, resources, err := legacyDeclaration(root)
		if err != nil {
			return migration, err
		}
		if declaration != nil {
			migration.declarations[root] = declaration
		}
		migration.member.CPUs = max(migration.member.CPUs, resources.CPUs)
		migration.member.MemoryMiB = max(migration.member.MemoryMiB, resources.MemoryMiB)
		location := records.Locations[index+1]
		file := filepath.Join(root, workspaceProject)
		data, found, err := base.ReadHostFileIfPresent(file)
		if err != nil {
			return migration, err
		}
		if !found {
			continue
		}
		value, err := config.ParseYAML(string(data))
		if err != nil {
			return migration, fmt.Errorf("reading %s: %w", file, err)
		}
		project, _ := value.(map[string]any)
		services, _ := project["services"].(map[string]any)
		scope := func(key string) string {
			service, _ := services[key].(map[string]any)
			kind, _ := service["name"].(string)
			name, _ := service["workspace"].(string)
			if strings.EqualFold(kind, "branvil") {
				return name
			}
			return ""
		}
		tickets, code := scope("ticket_service"), scope("code_hosting_service")
		if tickets != "" && code != "" && !strings.EqualFold(tickets, code) {
			//lint:ignore ST1005 Preserve the existing CLI sentence.
			return migration, fmt.Errorf("%s: tickets use workspace %s and code hosting uses %s. Set both services to the workspace that should own the execution settings. Runs will use only the repositories of that workspace.", location, tickets, code)
		}
		name := tickets
		if name == "" {
			name = code
		}
		if name == "" {
			digest := sha256.Sum256([]byte(location))
			migration.roots["workspace-"+hex.EncodeToString(digest[:8])] = location
			continue
		}
		name = strings.ToLower(name)
		if !branvil.ValidWorkspaceName(name) {
			return migration, fmt.Errorf("%s: invalid workspace %s", location, name)
		}
		if other, found := migration.roots[name]; found {
			//lint:ignore ST1005 Preserve the existing CLI sentence.
			return migration, fmt.Errorf("Workspace %s is configured in both %s and %s. Leave the workspace selected only in the execution settings that should continue running for its repositories.", name, other, location)
		}
		migration.roots[name] = location
		for _, key := range []string{"ticket_service", "code_hosting_service"} {
			if service, ok := services[key].(map[string]any); ok {
				delete(service, "workspace")
			}
		}
		migration.projects[root] = project
	}
	if migration.member.CPUs == 0 {
		migration.member = config.DefaultResources()
	}
	return migration, nil
}

func (m workspaceMigration) discardIndexes() error {
	for _, root := range m.files {
		writes := base.NewSharedWrites(m.files[0], root)
		if err := writes.Transaction(observability.OpenRunStore(root).DiscardIndex); err != nil {
			return err
		}
	}
	return nil
}

func (m workspaceMigration) apply() error {
	for _, root := range m.files[1:] {
		writes := base.NewSharedWrites(m.files[0], root)
		if err := writes.Transaction(func(writer *base.Writer) error {
			if declaration, ok := m.declarations[root]; ok {
				if err := writer.WriteJSON(filepath.Join(root, ".guildbotics/config", config.AgentEnvironmentPath), declaration); err != nil {
					return err
				}
				if err := writer.WriteJSON(filepath.Join(root, ".guildbotics/state/schema.json"), map[string]any{"schema_version": base.SharedRecordSchemaVersion}); err != nil {
					return err
				}
			}
			store := observability.OpenRunStore(root)
			if err := store.DiscardIndex(writer); err != nil {
				return err
			}
			if project, found := m.projects[root]; found {
				if err := writer.WriteJSON(filepath.Join(root, workspaceProject), project); err != nil {
					return err
				}
			}
			return migrateRunURLs(root, writer)
		}); err != nil {
			return err
		}
	}
	return nil
}

func migrateRunURLs(root string, writer *base.Writer) error {
	dir := filepath.Join(root, ".guildbotics", "state", "task-runs")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		path := filepath.Join(dir, entry.Name(), "result.json")
		raw, found, err := base.ReadHostFileIfPresent(path)
		if err != nil {
			return err
		}
		if !found {
			continue
		}
		var record map[string]jsontext.Value
		if err := json.Unmarshal(raw, &record); err != nil {
			return err
		}
		if rewriteRun(record) {
			if err := writer.WriteJSON(path, record); err != nil {
				return err
			}
		}
	}
	return nil
}

func rewriteRun(record map[string]jsontext.Value) bool {
	rewrite := func(fields map[string]jsontext.Value, keys ...string) bool {
		changed := false
		for _, key := range keys {
			var value string
			if raw, found := fields[key]; found && json.Unmarshal(raw, &value) == nil {
				if updated, ok := branvil.LegacyItemURL(value); ok {
					fields[key], _ = json.Marshal(updated)
					changed = true
				}
			}
		}
		return changed
	}
	changed := false
	for _, value := range []struct {
		parent string
		keys   []string
	}{
		{"work_identity", []string{"ticket_url", "pull_request_url"}},
		{"attributes", []string{"target.url", "target.pull_request_url"}},
		{"result", []string{"subject_id", "subject_url"}},
	} {
		var fields map[string]jsontext.Value
		if raw, found := record[value.parent]; found && json.Unmarshal(raw, &fields) == nil && rewrite(fields, value.keys...) {
			record[value.parent], _ = json.Marshal(fields)
			changed = true
		}
	}
	var entries []map[string]jsontext.Value
	if raw, found := record["provider_evidence"]; found && json.Unmarshal(raw, &entries) == nil {
		updated := false
		for _, item := range entries {
			var payload, target map[string]jsontext.Value
			if json.Unmarshal(item["payload"], &payload) == nil && json.Unmarshal(payload["target"], &target) == nil &&
				rewrite(target, "url", "id") {
				payload["target"], _ = json.Marshal(target)
				item["payload"], _ = json.Marshal(payload)
				updated = true
			}
		}
		if updated {
			record["provider_evidence"], _ = json.Marshal(entries)
			changed = true
		}
	}
	return changed
}

const legacyAdminToken = "BRANVIL_ADMIN_TOKEN"

func upgradeIdentity(root string, device config.DeviceKey) error {
	writes := base.NewSharedWrites(root, "")
	dir := filepath.Join(root, ".guildbotics", "config")
	connections := filepath.Join(dir, "connections")
	connection := filepath.Join(connections, "branvil.yml")
	return writes.Transaction(func(writer *base.Writer) error {
		members := filepath.Join(dir, "team", "members")
		entries, err := os.ReadDir(members)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		keys := []string{legacyAdminToken}
		edits := make(map[string]map[string]any)
		for _, member := range entries {
			if !member.IsDir() {
				continue
			}
			file := filepath.Join(members, member.Name(), "identity.yml")
			raw, found, err := base.ReadHostFileIfPresent(file)
			if err != nil {
				return err
			}
			if !found {
				continue
			}
			value, err := config.ParseYAML(string(raw))
			if err != nil {
				return base.RecordDecodeError("", file, err)
			}
			fields, ok := value.(map[string]any)
			if !ok {
				return errors.New(base.T("", "runtime.decode.record_yaml_mapping", "source", file))
			}
			for _, suffix := range []string{"BRANVIL_TOKEN", "BRANVIL_TOKEN_ID"} {
				keys = append(keys, config.PersonSecretName(member.Name(), suffix))
			}
			account, _ := fields["account_info"].(map[string]any)
			if _, found := account["branvil_username"]; found {
				delete(account, "branvil_username")
				if len(account) == 0 {
					delete(fields, "account_info")
				}
				edits[file] = fields
			}
		}
		index, err := config.ReadSecretIndex(dir)
		if err != nil {
			return err
		}
		keys = slices.DeleteFunc(keys, func(name string) bool { return !slices.Contains(index, name) })
		_, connectionFound, err := base.ReadHostFileIfPresent(connection)
		if err != nil {
			return err
		}
		if len(keys) == 0 && len(edits) == 0 && len(entries) == 0 && !connectionFound {
			return nil
		}
		if len(keys) != 0 {
			store, err := config.NewSecretStore(writes, config.IdentityScope, device)
			if err != nil {
				return err
			}
			if err := store.DeleteManyWith(writer, keys); err != nil {
				return err
			}
		}
		if err := writer.WriteJSON(filepath.Join(root, ".guildbotics", "state", "schema.json"),
			map[string]any{"schema_version": base.SharedRecordSchemaVersion}); err != nil {
			return err
		}
		for path, fields := range edits {
			if err := writer.WriteJSON(path, fields); err != nil {
				return err
			}
		}
		if connectionFound {
			if err := writer.Delete(connection); err != nil {
				return err
			}
			left, err := os.ReadDir(connections)
			if err != nil {
				return err
			}
			if len(left) == 0 {
				return writer.RemoveTree(connections)
			}
		}
		return nil
	})
}

func legacyDeclaration(root string) (map[string]any, config.Resources, error) {
	path := filepath.Join(root, ".guildbotics/config", config.AgentEnvironmentPath)
	raw, found, err := base.ReadHostFileIfPresent(path)
	if err != nil || !found {
		return nil, config.DefaultResources(), err
	}
	value, err := config.ParseYAML(string(raw))
	if err != nil {
		return nil, config.Resources{}, err
	}
	fields, _ := value.(map[string]any)
	if _, ok := fields["resources"]; !ok {
		return nil, config.DefaultResources(), nil
	}
	resources, err := config.LegacyResources(path, fields)
	delete(fields, "resources")
	return fields, resources, err
}
