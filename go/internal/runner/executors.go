package runner

import (
	"context"

	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/runner/executor"
	"guildbotics/go/internal/runner/native"
)

// Linux image synchronization and member runs still depend on Linux health.
type executors struct {
	executor.Executor
	native native.Executor
}

// WithNative also runs jobs for the machine's own OS.
func WithNative(e executor.Executor, local native.Executor) executor.Executor {
	return executors{e, local}
}

// ResolveImage resolves the image of job where it runs.
func (e executors) ResolveImage(ctx context.Context, job *ci.JobDef, log chan<- []byte) (string, *executor.ImageLock, error) {
	if job.OS != "" {
		digest, err := e.native.ResolveImage(job)
		return digest, nil, err
	}
	return e.Executor.ResolveImage(ctx, job, log)
}

// Run runs the job on its OS.
func (e executors) Run(ctx context.Context, job *executor.JobRun, log chan<- []byte) executor.Outcome {
	if job.Job.OS != "" {
		return e.native.Run(ctx, job, log)
	}
	return e.Executor.Run(ctx, job, log)
}

// Sweep removes the leftovers of both.
func (e executors) Sweep(ctx context.Context) {
	e.Executor.Sweep(ctx)
	e.native.Sweep(ctx)
}
