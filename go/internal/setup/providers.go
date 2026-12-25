package setup

import (
	"guildbotics/go/internal/config"
)

// providerDefinitions are the model providers' default definitions, by
// provider: the templates', each replaced by the workspace's in configDir
// ("" for none). A definition that holds nothing, or is not YAML, leaves the
// template's.
func providerDefinitions(templates, configDir string) (map[string]map[string]any, error) {
	const models = IntelligenceRoot + "/models"
	definitions := map[string]map[string]any{}
	for _, dir := range []string{templates, configDir} {
		if dir == "" {
			continue
		}
		view := config.ViewOf(dir)
		entries, err := view.ReadDir(models)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if entry.Type().IsRegular() {
				continue
			}
			file, err := view.ReadConfig(models + "/" + entry.Name() + "/default.yml")
			if err != nil {
				return nil, err
			}
			if file == nil {
				continue
			}
			value, _ := file.Value()
			if definition := mappingValue(value); len(definition) > 0 || definitions[entry.Name()] == nil {
				definitions[entry.Name()] = definition
			}
		}
	}
	return definitions, nil
}

// ProviderEnvKeys are the environment variables the model providers read
// their API keys from, by provider.
func ProviderEnvKeys(templates, configDir string) (map[string]string, error) {
	definitions, err := providerDefinitions(templates, configDir)
	keys := map[string]string{}
	for provider, definition := range definitions {
		if key := textAt(definition, "api_key_env", ""); key != "" {
			keys[provider] = key
		}
	}
	return keys, err
}
