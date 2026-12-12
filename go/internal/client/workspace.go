package client

import (
	"errors"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/workspace"
)

// WorkspaceLocation validates and normalizes a caller-selected workspace.
func WorkspaceLocation(path, language string, env base.LookupEnv) (string, error) {
	home := base.UserHome(env)
	if home == "" {
		return "", errors.New(base.T(language, "cli.workspace.home_required"))
	}
	root, err := environment.WorkspaceLocation(path, home)
	return root, localizedFailure(err, language)
}

// WorkspaceSelection resolves a CLI workspace without updating the registry.
func WorkspaceSelection(data, explicit, language, missing string, env base.LookupEnv) (string, error) {
	if explicit == "" {
		root, _ := env(workspace.RootEnv)
		conf, _ := env(workspace.ConfigDirEnv)
		var err error
		explicit, err = workspace.Resolve(data, root, conf)
		if err != nil {
			return "", err
		}
	}
	if explicit == "" {
		return "", errors.New(base.T(language, missing))
	}
	return WorkspaceLocation(explicit, language, env)
}

// RegistryError gives the caller the repair instructions for a damaged registry.
func RegistryError(err error, language string) error {
	if issue, ok := errors.AsType[*workspace.RegistryError](err); ok {
		return errors.New(base.T(language, "safe_paths.registry", "path", issue.Path, "reason", issue.Err.Error()))
	}
	return err
}
