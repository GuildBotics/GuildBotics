package runner

import (
	"context"
	"slices"

	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/runner/executor"
	"guildbotics/go/internal/runner/native"
)

// executors runs each job where its image is: an image of the machine's own
// OS in native, any other in the embedded executor, whose readiness is the
// runner's. Without a usable native, the runner goes on without its images.
type executors struct {
	executor.Executor
	native *native.Tart
}

// WithNative is e that also runs the jobs on images of the machine's own OS,
// in tart.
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
	inventory.Images = append(slices.DeleteFunc(inventory.Images, func(image ci.Image) bool {
		return ci.NativeImage(image.Reference)
	}), own.Images...)
	if inventory.Detail != "" && own.Detail != "" {
		inventory.Detail += "; "
	}
	inventory.Detail += own.Detail
	return inventory, nil
}

// ResolveImage resolves image where its jobs run.
func (e executors) ResolveImage(ctx context.Context, image string, log chan<- []byte) (string, *executor.ImageLock, error) {
	if ci.NativeImage(image) {
		digest, err := e.native.ResolveImage(image)
		return digest, nil, err
	}
	return e.Executor.ResolveImage(ctx, image, log)
}

// Run runs the job where its image is.
func (e executors) Run(ctx context.Context, job *executor.JobRun, log chan<- []byte) executor.Outcome {
	if ci.NativeImage(job.Job.Image) {
		return e.native.Run(ctx, job, log)
	}
	return e.Executor.Run(ctx, job, log)
}

// Sweep removes the leftovers of both.
func (e executors) Sweep(ctx context.Context) {
	e.Executor.Sweep(ctx)
	e.native.Sweep(ctx)
}
