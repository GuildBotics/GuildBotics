package branvil

import (
	"context"
	"errors"
	"maps"
	"path/filepath"
	"slices"

	"guildbotics/go/internal/branvil/cifile"
	"guildbotics/go/internal/runner/executor"
)

// RunnerOperation batches a whole image operation so its lock never crosses processes.
type RunnerOperation struct {
	Home, Action, Target string
	Uses                 map[string][]ciUsedBy
}

// RunnerResult is the cache view or the image references just stored.
type RunnerResult struct {
	Executor ciExecutorView
	Images   ciImagesView
	Loaded   []cifile.Loaded
}

func (a *App) runExecutor(ctx context.Context, op RunnerOperation) (RunnerResult, error) {
	hub := a.hubRunner()
	root := hub.DataDir
	if root == "" {
		root = filepath.Join(filepath.Dir(a.Config.DataDir), "runner")
	}
	op.Home = filepath.Join(a.Config.Runner.Root(root), "msb-home")
	if hub.Execute != nil {
		return hub.Execute(ctx, op)
	}
	return op.Run(ctx, executor.NewMicrosandbox(executor.Options{Home: op.Home, Runner: HubRunnerName, RuntimeError: errors.New("this host gives the Hub runner no runtime")}))
}

func (op RunnerOperation) Run(ctx context.Context, ms *executor.Microsandbox) (view RunnerResult, err error) {
	switch op.Action {
	case "sweep":
		ms.Sweep(ctx)
	case "pull", "load":
		view.Loaded, err = op.change(ctx, ms)
		if err == nil {
			ms.Collect(ctx)
		}
	case "view":
		uses := op.Uses
		required := slices.Sorted(maps.Keys(uses))
		view.Executor.Home = ms.Home()
		view.Images = ciImagesView{Cached: []ciCachedImage{}, Missing: []ciMissing{}}
		if msb, err := ms.RuntimeBinary(); err == nil {
			view.Executor.MSB = &msb
		} else {
			view.Executor.Problem = ptr(err.Error())
		}
		images := &view.Images
		if view.Executor.MSB != nil {
			list, err := ms.Images(ctx)
			if err != nil {
				images.Error = ptr(err.Error())
			}
			for _, i := range list {
				images.Cached = append(images.Cached, ciCachedImage{Reference: i.Reference, Digest: i.ConfigDigest,
					SizeBytes: i.SizeBytes, CreatedAt: i.CreatedAt, UsedBy: []ciUsedBy{}})
			}
		}
		for _, image := range required {
			if view.Executor.MSB != nil && images.Error == nil {
				// Without the lock: a load in progress holds it for minutes.
				held, err := ms.Inspect(ctx, image)
				if err != nil {
					images.Error = ptr(err.Error())
				} else if held != nil {
					if i := slices.IndexFunc(images.Cached, func(c ciCachedImage) bool { return c.Reference == held.Reference }); i >= 0 {
						images.Cached[i].UsedBy = append(images.Cached[i].UsedBy, uses[image]...)
						continue
					}
				}
			}
			images.Missing = append(images.Missing, ciMissing{Image: image, Repositories: uses[image]})
		}
	default:
		err = errors.New("unknown runner operation")
	}
	return view, err
}

func (op RunnerOperation) change(ctx context.Context, ms *executor.Microsandbox) ([]cifile.Loaded, error) {
	lock, err := ms.LockImages(ctx, true, nil)
	if err != nil {
		return nil, err
	}
	defer lock.Release()
	if op.Action == "pull" {
		reference := op.Target
		if err := ms.Pull(ctx, reference); err != nil {
			return nil, err
		}
		info, err := ms.Inspect(ctx, reference)
		if err == nil && info == nil {
			err = operationFailure("The SDK did not register the pulled image")
		}
		if err != nil {
			return nil, err
		}
		return []cifile.Loaded{{Reference: info.Reference}}, nil
	}
	stored := op.Target
	names, err := ms.Load(ctx, stored)
	if err != nil {
		return nil, err
	}
	loaded := make([]cifile.Loaded, len(names))
	for i, name := range names {
		loaded[i] = cifile.Loaded{Reference: name}
	}
	return loaded, nil
}
