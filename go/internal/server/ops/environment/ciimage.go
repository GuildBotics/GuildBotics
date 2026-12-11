package environment

import (
	"errors"
	"os"
	"path/filepath"

	"guildbotics/go/internal/config"
)

// Loading an archive with `--ci` registers it with the Hub for the runners
// of its CPU, through the server's ci-images routes. The command polls the
// load's operation until it ends.

// CIImagesOffered is whether workspace's team hosts its code on the
// embedded code host, the only one whose runners take CI images.
func CIImagesOffered(workspace string) (bool, error) {
	text, err := os.ReadFile(filepath.Join(workspace, ".guildbotics", "config", "team", "project.yml"))
	if err != nil {
		return false, err
	}
	project, err := config.ParseYAML(string(text))
	if err != nil {
		return false, err
	}
	root, _ := project.(map[string]any)
	services, _ := root["services"].(map[string]any)
	hosting, _ := services["code_hosting_service"].(map[string]any)
	return hosting["name"] == "branvil", nil
}

// CIImageResult is what the load of the archive at path (as the server
// was given it) has come to in operation: the references it loaded once it
// succeeded, nil while it runs. Another operation in its place, a failure
// and a lost outcome are errors.
func CIImageResult(operation map[string]any, path string) ([]string, error) {
	if operation == nil {
		return nil, errors.New("CI image load outcome was lost")
	}
	if operation["kind"] != "load" || operation["target"] != path {
		return nil, errors.New("CI image load was superseded by another operation")
	}
	switch operation["state"] {
	case "running":
		return nil, nil
	case "succeeded":
		images, ok := operation["loaded"].([]any)
		if !ok {
			return nil, errors.New("CI image result is malformed")
		}
		references := []string{}
		for _, image := range images {
			entry, _ := image.(map[string]any)
			reference, ok := entry["reference"].(string)
			if !ok {
				return nil, errors.New("CI image reference is malformed")
			}
			references = append(references, reference)
		}
		return references, nil
	}
	return nil, errors.New("CI image load failed")
}
