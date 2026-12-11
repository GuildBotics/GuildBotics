package setup

import (
	"encoding/json/v2"
	"os"
	"path/filepath"

	"guildbotics/go/internal/config"
)

// ProviderEnvKeys are the environment variables the model providers read
// their API keys from, by provider: the templates' definitions, each
// replaced by the workspace's under models. A definition that holds nothing
// leaves the template's.
func ProviderEnvKeys(templates, models string) map[string]string {
	keys := map[string]string{}
	for _, root := range []string{filepath.Join(templates, "intelligences", "models"), models} {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			text, err := os.ReadFile(filepath.Join(root, entry.Name(), "default.yml"))
			if err != nil {
				continue
			}
			value, err := config.ParseYAML(string(text))
			definition, ok := value.(map[string]any)
			if err != nil || !ok || len(definition) == 0 {
				continue
			}
			delete(keys, entry.Name())
			env := ""
			switch v := definition["api_key_env"].(type) {
			case nil:
			case string:
				env = v
			default:
				encoded, _ := json.Marshal(v)
				env = string(encoded)
			}
			if env != "" {
				keys[entry.Name()] = env
			}
		}
	}
	return keys
}
