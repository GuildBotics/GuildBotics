//go:build !cgo

package client

import (
	"context"
	"errors"
	"guildbotics/go/internal/base"
)

func enrollRunner(ctx context.Context, m Machine, _ string) error {
	return errors.New(base.T(language(ctx, m.Env.Lookup), "cli.server.runner_unavailable"))
}
func removeRunner(context.Context, Machine, int) error { return nil }
