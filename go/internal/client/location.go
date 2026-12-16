package client

import "guildbotics/go/internal/environment"

func workspaceLocation(path, home string) (string, error) {
	return environment.WorkspaceLocation(path, home)
}
