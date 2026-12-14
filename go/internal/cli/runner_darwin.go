//go:build !cgo

package cli

import (
	"context"
	"errors"
	"io"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/client"
)

// The cross-built client has no native microVM SDK.
func runRunner(ctx context.Context, _ []string, _ RunnerArgs, _ string, env client.Environment, _, stderr io.Writer) int {
	return failed(stderr, errors.New(base.T(client.Language(ctx, env.Lookup), "cli.server.runner_unavailable")))
}
