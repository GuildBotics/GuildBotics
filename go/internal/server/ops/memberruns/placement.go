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

// Place reserves a machine for the run and records it on the run.
func (p *Placer) Place(ctx context.Context, run commands.Placing) (*commands.Placed, error) {
	hubPlaced := &commands.Placed{Guest: run.Guest, Runner: HubRunner, Slot: environment.VolumeKey(run.Command.RunID), Release: func() {}}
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
	if run.Waiting != nil {
		run.Waiting(true)
		defer run.Waiting(false)
	}
	work.reportWait = commands.WaitReporter(ctx)
	place, registration, err := p.Hub.Reserve(waiting, app, work)
	if work.reportWait != nil {
		work.reportWait("")
	}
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
			return nil, &commands.PlacementFailure{Code: commands.RunnerCapacity, ErrorType: "CommandError", Say: refusal.Render}
		}
		return nil, &commands.PlacementFailure{ErrorType: "CommandError", Say: func(string) string { return err.Error() }}
	}
	recordRunner(run, place.Runner(), registration.LostCheckout())
	lease := place.Lease()
	if lease == nil {
		return &commands.Placed{Guest: run.Guest, Runner: HubRunner, Slot: place.Checkout(), KeepCheckout: work.checkout != nil && work.checkout.Subject != "", Release: registration.Release}, nil
	}
	guest := newRemote(run.Guest, lease, staging{workspace: c.Workspace, person: c.PersonID, kind: c.WorkKind,
		identity: c.WorkIdentity, data: run.Host.Data, pkg: run.Host.Package}, run.Log)
	return &commands.Placed{Guest: guest, Runner: lease.Runner(), Slot: lease.Slot(), Release: registration.Release,
		Checkpoint: guest.Checkpoint}, nil
}

// work is the run as the queue takes it: with a checkout any machine
// holding its snapshot may run, or Hub-only.
func (p *Placer) work(host environment.Host, c environment.Command, device *environment.Device, app *branvil.App, allocation ci.Usage) (*Work, error) {
	snapshot, err := remoteSnapshot(host, device)
	if err != nil {
		return nil, err
	}
	data := []byte(c.RunID)
	repository, subject := "", ""
	for _, kind := range []string{"tickets", "pulls"} {
		if repo, _, ok := app.ItemOf(c.WorkIdentity, kind); ok {
			data, err = json.Marshal([]string{c.Workspace, c.PersonID, c.WorkKind, c.WorkIdentity})
			if err != nil {
				return nil, err
			}
			subject = c.WorkIdentity
			repository = c.Workspace + ":" + c.PersonID + ":" + repo
			break
		}
	}
	sum := sha256.Sum256(data)
	key := hex.EncodeToString(sum[:])
	return WithCheckout(c.RunID, Checkout{Key: key, Repository: repository, Subject: subject, Snapshot: snapshot}, allocation), nil
}

// remoteSnapshot is the snapshot a runner needs for this run.
func remoteSnapshot(host environment.Host, device *environment.Device) (Snapshot, error) {
	if device.Image != nil {
		recipe, err := environment.LoadRecipe(filepath.Join(host.Package, "templates"))
		if err != nil {
			return Snapshot{}, err
		}
		return CustomSnapshot(*device.Image, recipe), nil
	}
	name := device.View("en").Snapshot.Name
	return DefaultSnapshot(name), nil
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
