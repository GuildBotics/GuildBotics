package hubcli

import (
	"encoding/json/v2"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
)

// Member documents have no version field. The retired keys identify the
// previous shape even in roots without a state/schema.json marker.
func upgradeMemberSettings(roots dataRoots, _ string, stage func(string) (string, error)) error {
	for index, root := range roots.Files {
		name := "member.yml"
		if index == 0 {
			name = "identity.yml"
		}
		dir := filepath.Join(root, ".guildbotics/config/team/members")
		entries, err := base.WorkspaceArea(root).ReadDir(dir)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}

			path := filepath.Join(dir, entry.Name(), name)
			raw, ok, err := base.ReadHostFileIfPresent(path)
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			edit, err := memberSettingsV7(path, raw, true)
			if err != nil {
				return base.RecordDecodeError("", path, err)
			}
			if edit == nil {
				continue
			}
			copyPath, err := stage(path)
			if err != nil {
				return err
			}
			info, err := os.Stat(copyPath)
			if err != nil {
				return err
			}
			if err := base.AtomicWriteMode(copyPath, edit, info.Mode().Perm()); err != nil {
				return err
			}
		}
	}
	return nil
}

func memberSettingsV7(file string, raw []byte, upgrade bool) ([]byte, error) {
	if err := checkText(raw); err != nil {
		return nil, err
	}
	value, err := config.ParseYAML(string(raw))
	if err != nil {
		return nil, err
	}
	fields, ok := value.(map[string]any)
	if !ok {
		return nil, errors.New(base.T("", "runtime.decode.record_yaml_mapping", "source", file))
	}
	if err := checkConfigSchema(fields); err != nil {
		return nil, err
	}
	profile, _ := fields["profile"].(map[string]any)
	key := "roles"
	changed := false
	if filepath.Base(file) == "identity.yml" {
		key = "character"
		_, changed = fields["relationships"]
		delete(fields, "relationships")
	}
	if _, found := profile[key]; found {
		changed = true
		delete(profile, key)
		if len(profile) == 0 {
			delete(fields, "profile")
		}
	}
	if !changed {
		return nil, nil
	}
	if !upgrade {
		return nil, errors.New(base.T("", "runtime.decode.member_upgrade"))
	}
	return json.Marshal(fields, json.Deterministic(true))
}
