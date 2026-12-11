package executortest

import (
	"context"
	"log/slog"

	"guildbotics/go/internal/runner/executor"
	"guildbotics/go/internal/vm"
	"guildbotics/go/internal/vm/vmtest"
)

// Runtime is the executor of the runner named runner over the runtime under
// home, placed from vmtest.Bundle: its image cache loads and inspects
// images, and it boots no microVM. The process is bound to home from then
// on (vm.Open), so a test calls it in a role of its test binary.
func Runtime(ctx context.Context, home, runner string) (*executor.Microsandbox, error) {
	r, err := vm.Open(ctx, home, vmtest.Bundle)
	return executor.NewMicrosandbox(executor.Options{
		Home: home, Runtime: r, RuntimeError: err, Runner: runner, Log: slog.New(slog.DiscardHandler),
	}), err
}
