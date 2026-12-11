package memberruns

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"path/filepath"
	"sync/atomic"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/server/ops/commands"
	"guildbotics/go/internal/workspace"
)

// Placer places each run on the Hub's machine or a runner's, through
// the Hub's queue, once a code host is attached: CI and member runs share
// each machine's slots.
type Placer struct {
	Hub *Hub
	// App is the code host attached now; nil while none is, when every run
	// stays on the Hub's machine without a reservation.
	App func() *branvil.App
}

// remoteWork are the kinds of work a runner on another machine may take:
// they work in a checkout of their own.
var remoteWork = map[string]bool{"ticket": true, "ticket_mention": true, "pull_request": true, "pull_request_review": true}

// Place reserves a machine for the run and records it on the run.
func (p *Placer) Place(ctx context.Context, run commands.Placing) (*commands.Placed, error) {
	hubPlaced := &commands.Placed{Guest: run.Guest, Runner: HubRunner, Release: func() {}}
	var app *branvil.App
	if p.App != nil {
		app = p.App()
	}
	if p.Hub == nil || app == nil {
		return hubPlaced, nil
	}
	c := run.Command
	device := environment.ReadDevice(ctx, run.Host, c.Workspace, run.Guest.Machine())
	if device.Refusal != nil {
		// The run refuses to start on its own.
		return hubPlaced, nil
	}
	allocation := ci.Usage{Slots: 1, CPUs: uint64(device.Resources.CPUs), MemoryMiB: uint64(device.Resources.MemoryMiB)}
	work, err := p.work(run.Host, c, device, app, allocation)
	if err != nil {
		return nil, &commands.PlacementFailure{ErrorType: "CommandError", Say: func(string) string { return err.Error() }}
	}
	// A run still waiting for a machine when the stop interrupts it has
	// nothing to save, and leaves its place in the queue.
	waiting, stop := context.WithCancel(ctx)
	defer stop()
	var interrupted atomic.Bool
	go func() {
		select {
		case <-run.Interrupted:
			interrupted.Store(true)
			stop()
		case <-waiting.Done():
		}
	}()
	place, registration, err := p.Hub.Reserve(waiting, app, work)
	stop()
	switch {
	case errors.Is(err, ErrCancelled) && ctx.Err() != nil:
		return nil, ctx.Err()
	case errors.Is(err, ErrCancelled) && interrupted.Load():
		return nil, &commands.PlacementFailure{Code: "interrupted_for_stop", ErrorType: "InterruptedForStopError",
			Say: commands.Said("cli.server.member_runner_interrupted"), Deferred: true}
	case errors.Is(err, ErrRunnersDisabled):
		return nil, &commands.PlacementFailure{Code: "member_runners_disabled", ErrorType: "CommandError",
			Say: commands.Said("cli.server.member_runners_disabled"), Deferred: true}
	case err != nil:
		if refusal, ok := errors.AsType[*CapacityRefusal](err); ok {
			return nil, &commands.PlacementFailure{Code: "member_runner_capacity", ErrorType: "CommandError", Say: refusal.Render}
		}
		return nil, &commands.PlacementFailure{ErrorType: "CommandError", Say: func(string) string { return err.Error() }}
	}
	recordRunner(run, place.Runner(), registration.LostCheckout())
	lease := place.Lease()
	if lease == nil {
		return &commands.Placed{Guest: run.Guest, Runner: HubRunner, Slot: place.Checkout(), Release: registration.Release}, nil
	}
	guest := newRemote(run.Guest, lease, staging{workspace: c.Workspace, person: c.PersonID, kind: c.WorkKind,
		identity: c.WorkIdentity, data: run.Host.Data, pkg: run.Host.Package}, run.Log)
	return &commands.Placed{Guest: guest, Runner: lease.Runner(), Slot: lease.Slot(), Release: registration.Release,
		Checkpoint: guest.Checkpoint}, nil
}

// work is the run as the queue takes it: with a checkout any machine
// holding its snapshot may run, or Hub-only.
func (p *Placer) work(host environment.Host, c environment.Command, device *environment.Device, app *branvil.App, allocation ci.Usage) (*Work, error) {
	snapshot, remote, err := remoteSnapshot(host, c, device)
	if err != nil || !remote {
		return HubOnly(allocation), err
	}
	data, err := json.Marshal([]string{c.Workspace, c.PersonID, c.WorkKind, c.WorkIdentity})
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	key := hex.EncodeToString(sum[:])
	repository := key
	for _, kind := range []string{"tickets", "pulls"} {
		if repo, _, ok := app.ItemOf(c.WorkIdentity, kind); ok {
			repository = c.Workspace + ":" + c.PersonID + ":" + repo
			break
		}
	}
	return WithCheckout(c.RunID, Checkout{Key: key, Repository: repository, Subject: c.WorkIdentity, Snapshot: snapshot}, allocation), nil
}

// remoteSnapshot is the snapshot a runner on another machine boots for c:
// none for a run that only reads, works in a client's copy, does other
// work than a ticket's or pull request's, or may read the Hub machine's
// files.
func remoteSnapshot(host environment.Host, c environment.Command, device *environment.Device) (Snapshot, bool, error) {
	if c.Access.ReadOnly || c.ClientCopy || !remoteWork[c.WorkKind] {
		return Snapshot{}, false, nil
	}
	registered, err := workspace.Registered(host.Data)
	if err != nil {
		return Snapshot{}, false, err
	}
	access, err := environment.Resolve(environment.Exposure{Workspace: c.Workspace, Home: host.Home, Registered: registered})
	if err != nil {
		return Snapshot{}, false, err
	}
	if len(access.Grants) > 0 {
		return Snapshot{}, false, nil
	}
	if device.Image != nil {
		recipe, err := environment.LoadRecipe(filepath.Join(host.Package, "templates"))
		if err != nil {
			return Snapshot{}, false, err
		}
		return CustomSnapshot(*device.Image, recipe), true, nil
	}
	name := device.View("en").Snapshot.Name
	return DefaultSnapshot(name), name != "", nil
}

// recordRunner records on the run where it runs, and that its checkout was
// left on a runner gone quiet.
func recordRunner(run commands.Placing, runner string, lostCheckout bool) {
	c := run.Command
	err := base.NewSharedWrites(run.Host.IdentityRoot, c.Workspace).Transaction(func(w *base.Writer) error {
		return observability.OpenRunStore(c.Workspace).RecordRunner(w, c.RunID, runner, lostCheckout)
	})
	if err != nil && run.Log != nil {
		run.Log.Warn("cannot record the member runner", "error", err)
	}
}
