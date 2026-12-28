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
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/server/ops/commands"
)

// Placer places each run on the Hub's machine or a runner's, through
// the Hub's queue, once a code host is attached: CI and member runs use
// separate slots.
type Placer struct {
	Hub          *Hub
	Destinations func(string) [][2]string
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
	c := run.Command
	stageFiles := staging{workspace: c.Workspace, person: c.PersonID, kind: c.WorkKind, identity: c.WorkIdentity, data: run.Host.Data, pkg: run.Host.Package}
	if c.Claude == nil {
		local := &localGuest{Guest: run.Guest, staging: stageFiles}
		hubPlaced.Guest, hubPlaced.Checkpoint = local, local.checkpoint
	}
	if p.Hub == nil || app == nil && c.Claude == nil {
		return hubPlaced, nil
	}
	device := environment.ReadDevice(ctx, run.Host, c.Workspace, run.Guest.Machine())
	if err := device.Elsewhere(c.Tools); err != nil {
		// The run refuses to start on its own.
		return hubPlaced, nil
	}
	claude := claudeRun(run, device)
	if app == nil {
		if !claude.allowed(HubRunner) {
			return nil, toolFailure(commands.Said("cli.server.member_runner_tools"), c)
		}
		if unready := p.Hub.claudeHere(claude); unready != nil {
			return nil, toolFailure(unready.Render, c)
		}
		hubPlaced.LoginRefused, hubPlaced.ClaudeDisk = p.Hub.claudeOn(claude, HubRunner)
		return hubPlaced, nil
	}
	work := HubOnly()
	var err error
	if !run.HubOnly {
		work, err = p.work(run, device, app)
	}
	if err != nil {
		return nil, &commands.PlacementFailure{ErrorType: "CommandError", Say: func(string) string { return err.Error() }}
	}
	work.claude = claude
	if claude == nil {
		work.workspace = environment.VolumeKey(c.Workspace)
		view := device.View("")
		declaration, _ := json.Marshal([]any{device.Image, view.Network, view.DNS}, json.Deterministic(true))
		work.declaration = string(declaration)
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
	case errors.Is(err, ErrToolsNotChosen):
		return nil, toolFailure(commands.Said("cli.server.member_runner_tools"), c)
	case err != nil:
		if refusal, ok := errors.AsType[environment.ClaudeUnready](err); ok {
			return nil, toolFailure(refusal.Render, c)
		}
		if refusal, ok := errors.AsType[diskRefusal](err); ok {
			return nil, &commands.PlacementFailure{Code: "member_disk_paused", ErrorType: "CommandError", Say: refusal.Render, Deferred: true}
		}
		if refusal, ok := errors.AsType[*CapacityRefusal](err); ok {
			return nil, &commands.PlacementFailure{Code: commands.RunnerCapacity, ErrorType: "CommandError", Say: refusal.Render}
		}
		return nil, &commands.PlacementFailure{ErrorType: "CommandError", Say: func(string) string { return err.Error() }}
	}
	recordRunner(run, place.Runner(), registration.LostCheckout())
	release := func() {
		if c.WorkKind == "chat" && p.Destinations != nil {
			for _, dest := range p.Destinations(c.RunID) {
				kind := "pulls"
				if dest[0] == "ticket" {
					kind = "tickets"
				}
				if repo, _, ok := app.ItemOf(dest[1], kind); ok {
					key, err := checkoutKey(c, dest[0], dest[1])
					if err == nil {
						p.Hub.retain(place, key, repositoryKey(c, repo), dest[1])
					}
				}
			}
		}
		registration.Release()
	}
	refused, disk := p.Hub.claudeOn(claude, place.Runner())
	resources := config.Resources{CPUs: uint8(work.allocation.CPUs), MemoryMiB: uint32(work.allocation.MemoryMiB)}
	size := environment.AreaSize{Slots: work.size.slots, LogicalCPUs: work.logical}
	lease := place.Lease()
	if lease == nil {
		hubPlaced.AreaSize, hubPlaced.Resources = size, resources
		hubPlaced.Slot, hubPlaced.Release = place.Checkout(), release
		hubPlaced.KeepCheckout = c.WorkKind == "chat" || work.checkout != nil && work.checkout.Subject != ""
		hubPlaced.LoginRefused, hubPlaced.ClaudeDisk = refused, disk
		return hubPlaced, nil
	}
	guest := newRemote(run.Guest, lease, stageFiles, run.Log)
	return &commands.Placed{AreaSize: size, Resources: resources, Guest: guest, Runner: lease.Runner(), Slot: lease.Slot(), Release: release,
		Checkpoint: guest.Checkpoint, LoginRefused: refused, ClaudeDisk: disk}, nil
}

// toolFailure is a run whose tool no machine may or can run now: a chat
// request is told why, other work waits for its next run.
func toolFailure(say func(language string) string, c environment.Command) error {
	return &commands.PlacementFailure{Code: commands.ToolNotAllowed, ErrorType: "CommandError", Say: say, Deferred: c.WorkKind != "chat"}
}

// work is the run as the queue takes it: with a checkout any machine
// holding its snapshot may run, or Hub-only.
func (p *Placer) work(run commands.Placing, device *environment.Device, app *branvil.App) (*Work, error) {
	c := run.Command
	var err error
	sum := sha256.Sum256([]byte(c.RunID))
	key := hex.EncodeToString(sum[:])
	repository, subject := "", ""
	for _, kind := range []string{"tickets", "pulls"} {
		if repo, _, ok := app.ItemOf(c.WorkIdentity, kind); ok {
			key, err = checkoutKey(c, c.WorkKind, c.WorkIdentity)
			if err != nil {
				return nil, err
			}
			subject = c.WorkIdentity
			repository = repositoryKey(c, repo)
			break
		}
	}

	return WithCheckout(c.RunID, Checkout{Key: key, Repository: repository, Subject: subject, Snapshot: remoteSnapshot(run, device.Image)}), nil
}

// remoteSnapshot are the snapshots a runner may boot this run on: the one it
// builds with the AI CLI tools chosen for it, or what is left of that without
// one the run does not need.
// Read as each runner asks, so that a waiting run follows a changed choice.
func remoteSnapshot(run commands.Placing, image *config.BaseImage) Snapshot {
	return NewSnapshot(image, func(runner, held string) []string {
		if run.Command.Claude != nil {
			recipe, err := environment.ClaudeRecipe(filepath.Join(run.Host.Package, "templates"))
			if err != nil {
				run.Log.Warn("cannot read the member snapshot recipe", "error", err)
				return nil
			}
			return []string{recipe.Name(held)}
		}
		_, recipe, err := runnerRecipe(run.Host.Data, run.Host.Package, runner)
		if err != nil {
			run.Log.Warn("cannot read the member snapshot recipe", "error", err)
			return nil
		}
		var names []string
		for _, recipe := range recipe.With(run.Command.Tools) {
			names = append(names, recipe.Name(held))
		}
		return names
	})
}

// runnerRecipe is the recipe runner builds, with the AI CLI tools chosen for it.
func runnerRecipe(data, pkg, runner string) ([]string, environment.Recipe, error) {
	choices, err := environment.ReadChoices(data, pkg)
	if err != nil {
		return nil, environment.Recipe{}, err
	}
	tools := choices.Tools(runner)
	recipe, err := environment.LoadRecipe(filepath.Join(pkg, "templates"), tools)
	return tools, recipe, err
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

// checkoutKey names the clones of the member's work at url. Claude Code's
// environment writes its own: it runs as another user than the others.
func checkoutKey(c environment.Command, kind, url string) (string, error) {
	names := []string{c.Workspace, c.PersonID, kind, url}
	if c.Claude != nil {
		names = append(names, environment.ClaudeTool)
	}
	data, err := json.Marshal(names)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// repositoryKey names what a run can take over of an earlier one's clones.
func repositoryKey(c environment.Command, repo string) string {
	key := c.Workspace + ":" + c.PersonID + ":" + repo
	if c.Claude != nil {
		key += ":" + environment.ClaudeTool
	}
	return key
}

// retain records the chat's actual clone volume before releasing its slot.
func (h *Hub) retain(place Placement, key, repository, subject string) {
	slot := place.Checkout()
	if lease := place.Lease(); lease != nil {
		slot = lease.Slot()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.locations[key] = &location{Runner: place.Runner(), Slot: slot, Repository: repository, Subject: &subject}
	h.save()
}
