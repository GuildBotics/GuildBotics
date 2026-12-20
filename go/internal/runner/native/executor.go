package native

import (
	"context"

	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/runner/executor"
)

// Executor owns local images for the host OS. Linux uses a separate image store.
type Executor interface {
	Location() (name, directory, storage string)
	Inventory() executor.Inventory
	ResolveImage(*ci.JobDef) (string, error)
	Run(context.Context, *executor.JobRun, chan<- []byte) executor.Outcome
	Sweep(context.Context)
}
