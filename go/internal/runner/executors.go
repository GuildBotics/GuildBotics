package runner

import (
	"context"

	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/runner/executor"
	"guildbotics/go/internal/runner/native"
)

// executors runs a job for Linux in the embedded executor, whose readiness is
// the runner's, and one for the machine's own OS in native. Without a usable
// native, the runner goes on without its images.
type executors struct {
	executor.Executor
	native *native.Tart
}

// WithNative is e that also runs the jobs for macOS, in tart.
func WithNative(e executor.Executor, tart *native.Tart) executor.Executor {
	return executors{e, tart}
}

// Inventory is the images of both.
func (e executors) Inventory(ctx context.Context) (executor.Inventory, error) {
	inventory, err := e.Executor.Inventory(ctx)
	if err != nil {
		return inventory, err
	}
	own := e.native.Inventory()
	inventory.Images = append(inventory.Images, own.Images...)
	if inventory.Detail != "" && own.Detail != "" {
		inventory.Detail += "; "
	}
	inventory.Detail += own.Detail
	return inventory, nil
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
