//go:build !cgo

package client

import "guildbotics/go/internal/base"

func workspaceLocation(path, _ string) (string, error) { return base.HostDirectory(path, false) }
