package native

import (
	"context"

	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/runner/executor"
)

// Executor owns local images for the host OS. Linux uses a separate image store.
type Executor interface {
	// OS is the JobDef.OS of the jobs it runs.
	OS() string
	Location() (name, directory, storage string)
	Inventory() executor.Inventory
	// ResolveImage is the digest of the job's image; its error is an
	// executor.ImageMissing when that is not registered.
	ResolveImage(*ci.JobDef) (string, error)
	Run(context.Context, *executor.JobRun, chan<- []byte) executor.Outcome
	Sweep(context.Context)
}
