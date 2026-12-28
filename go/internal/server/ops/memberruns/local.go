package memberruns

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/protocol/memberrun"
	"guildbotics/go/internal/wire"
)

// The Hub stages the same selected tool files as a runner. Its checkpoints
// read directly from the live exchange, without a relay or an archive.
type localGuest struct {
	environment.Guest
	staging
	mu       sync.Mutex
	outputs  []output
	restored RestoredFiles
	live     map[string]string
}

func (g *localGuest) Run(ctx context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
	if len(e.LentMounts) == 0 {
		return g.Guest.Run(ctx, e)
	}
	root, err := os.MkdirTemp(filepath.Join(g.data, "run"), "member-local-")
	if err != nil {
		return wire.CommandReplyJson{}, err
	}
	defer os.RemoveAll(root)
	loan := e
	loan.Boot.Mounts = nil
	var indexes []int
	for i, m := range e.Boot.Mounts {
		if slices.Contains(e.LentMounts, m.Guest) {
			indexes = append(indexes, i)
			loan.Boot.Mounts = append(loan.Boot.Mounts, m)
		}
	}
	mounts, outputs, err := stage(loan, g.staging, root)
	if err != nil {
		return wire.CommandReplyJson{}, err
	}
	sources := map[int]string{}
	for i, m := range mounts {
		path := filepath.Join(root, "work-"+itoa(uint64(i)))
		if err := memberrun.Copy(filepath.Join(root, itoa(uint64(i))), path); err != nil {
			return wire.CommandReplyJson{}, err
		}
		e.Boot.Mounts[indexes[i]].Host = path
		sources[i] = path
		for _, file := range m.Generated {
			sources[int(file.Index)] = filepath.Join(path, file.Leaf)
		}
	}
	g.outputs = outputs
	g.live = map[string]string{}
	e.LiveMount = func(path, live string) {
		g.mu.Lock()
		defer g.mu.Unlock()
		for _, out := range outputs {
			if out.session && sources[out.index] == path {
				g.live[out.tool] = live
			}
		}
	}
	reply, err := g.Guest.Run(ctx, e)
	g.mu.Lock()
	defer g.mu.Unlock()
	g.live = nil
	for _, out := range outputs {
		src := sources[out.index]
		if _, statErr := os.Lstat(src); os.IsNotExist(statErr) {
			continue
		}
		// Filter links and non-regular entries before restoring untrusted output.
		clean := filepath.Join(root, "out-"+itoa(uint64(out.index)))
		if copyErr := memberrun.Copy(src, clean); copyErr != nil {
			return reply, errors.Join(err, copyErr)
		}
		if restoreErr := g.restored.restore(clean, out.path, out.baseline); restoreErr != nil {
			return reply, errors.Join(err, restoreErr)
		}
	}
	return reply, err
}

func (g *localGuest) checkpoint(ctx context.Context, tool, id string, persist func() (any, error)) (any, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for _, out := range g.outputs {
		if !out.session || out.tool != tool {
			continue
		}
		source := g.live[tool]
		if source == "" {
			return nil, errSessionMountMissing
		}
		tmp, err := os.MkdirTemp(filepath.Dir(out.baseline), "capture-")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(tmp)
		copied, err := memberrun.CopySession(source, tmp, out.patterns, id)
		if err != nil || !copied {
			return nil, err
		}
		if err := g.restored.restore(tmp, out.path, out.baseline); err != nil {
			return nil, err
		}
		return persist()
	}
	return persist()
}
