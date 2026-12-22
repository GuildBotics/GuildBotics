//lint:file-ignore ST1005 Preserve operator-facing errors from the existing Hub update command.

package hubcli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
)

type updaterEnvironment struct {
	Image struct {
		Reference string `json:"reference"`
		Present   bool   `json:"present"`
	} `json:"image"`
	Snapshot struct {
		State string `json:"state"`
	} `json:"snapshot"`
}

func (h *hubUpdater) inspect(ctx context.Context, sha, stage *string) error {
	operation := filepath.Join(h.dir, "operation")
	if blocked, err := h.blockedFile(ctx, *sha, "operation", operation, "The same Hub operation lock has persisted",
		"verify that its processes ended before removing "+base.ShellJoin(operation), h.wait); err != nil || blocked {
		return err
	}
	marker := filepath.Join(h.dir, "builds", "update-from")
	if blocked, err := h.blockedFile(ctx, *sha, "recovery", marker, "An interrupted update remains",
		"run "+h.script()+" recover", 0); err != nil || blocked {
		return err
	}
	*stage = "service"
	if err := h.restoreService(ctx); err != nil {
		return err
	}
	h.finishSnapshot(ctx, h.state.Attempt)
	*stage = "preflight"
	if _, err := os.Stat(operation); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	head, err := h.git(ctx, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return err
	}
	source, err := h.activeSource(ctx)
	if err != nil {
		return err
	}
	running := filepath.Base(source)
	prefs, err := base.ReadHubPreferences(h.dir)
	if err != nil {
		return err
	}
	var history branvil.HubReleaseList
	h.settings[preparedClients] = nil
	delete(h.settings, hubTag)
	if prefs.Channel == "" {
		history, err = h.localHistory(ctx, head, running, stage)
		if err != nil {
			return err
		}
	}
	*stage = "preflight"
	if !validCommit(running) {
		return errors.New("Invalid running build source")
	}
	if prefs.Channel != "" {
		*stage = "releases"
		history, err = h.publicHistory(ctx, running, prefs)
		if err != nil {
			return err
		}
	}
	h.clearBlocker("releases")
	h.clearBlocker("preflight")
	*stage = "checkout"
	if !history.SinceOnMain {
		h.blocker(ctx, head, *stage, "Checkout cannot fast-forward to the release",
			"restore "+base.ShellJoin(h.checkout)+" to a checkout on origin/main", "", 0)
		return nil
	}
	h.clearBlocker(*stage)
	interrupted, err := h.reconcile(ctx, running)
	if err != nil {
		return err
	}
	releases := make([]branvil.HubRelease, 0, len(history.Releases))
	for _, release := range history.Releases {
		if !validCommit(release.SHA) {
			return errors.New("Invalid release SHA")
		}
		if running != head {
			applied, err := h.includes(ctx, running, release.SHA)
			if err != nil {
				return err
			}
			if applied {
				continue
			}
		}
		releases = append(releases, release)
	}
	if len(releases) == 0 {
		return h.skipUpdate(ctx, interrupted)
	}
	*stage = "migration"
	candidate, reason, err := h.candidate(ctx, running, releases)
	if err != nil {
		return err
	}
	if candidate == nil {
		h.blocker(ctx, head, *stage, reason,
			base.T(h.language, "cli.server.wait_upgrade"), "", 0)
		return nil
	}
	*sha = candidate.SHA
	if h.unsuccessful(*sha) {
		return h.skipUpdate(ctx, interrupted)
	}
	dirty, err := h.git(ctx, "status", "--porcelain")
	if err != nil {
		return err
	}
	if dirty != "" {
		h.fail(ctx, *sha, "checkout", "Checkout has uncommitted changes", "commit or remove the changes in "+base.ShellJoin(h.checkout), "")
		return nil
	}
	confirmed, err := h.confirmRequirements(ctx, running, *candidate)
	if err != nil || !confirmed {
		return err
	}
	*stage = "clients"
	if prefs.Channel != "" {
		if err := publicClients(ctx, filepath.Join(*h.settings[base.HomeEnv], "data"), candidate.Name, *sha); err != nil {
			h.state.Check.State = checkFailure(err)
			h.persist()
			return err
		}
	} else {
		var prepared any
		if err := h.cli(ctx, &prepared, "server", "hub-clients", "--checkout", h.checkout, "--sha", *sha); err != nil {
			return err
		}
	}
	h.clearBlocker(*stage)
	*stage = "image"
	var environment updaterEnvironment
	if err := h.cli(ctx, &environment, "environment", "status", "--format", "json"); err != nil {
		return err
	}
	h.clearBlocker(*stage)
	if !environment.Image.Present && environment.Image.Reference != "" {
		h.fail(ctx, *sha, *stage, "Custom base image is not loaded: "+environment.Image.Reference,
			"load the declared image with "+h.guildbotics()+" environment image load", "")
		return nil
	}
	*stage = "service"
	var service serviceState
	if err := h.cli(ctx, &service, "service", "status"); err != nil {
		return err
	}
	if !service.Server {
		h.blocker(ctx, *sha, *stage, "Server is not running", "inspect the server log and run "+h.script()+" restart or recover", "", 0)
		return nil
	}
	var workspace struct {
		Root string `json:"workspace"`
	}
	if err := h.cli(ctx, &workspace, "workspace", "current", "--format", "json"); err != nil {
		return err
	}
	if workspace.Root == "" {
		return errors.New("Workspace is unavailable")
	}
	h.clearBlocker(*stage)
	current, err := base.ReadHubPreferences(h.dir)
	if err != nil || current != prefs {
		return err
	}
	if prefs.Channel != "" {
		h.settings[hubTag] = &candidate.Name
		h.settings[preparedClients] = sha
		if err := base.AtomicWriteMode(filepath.Join(h.dir, "release-tags", *sha), []byte(candidate.Name), 0600); err != nil {
			return err
		}
	}
	return h.apply(ctx, *sha, workspace.Root, marker, reason, prefs.Request, stage)
}

// A successful check can reveal an earlier activation failure again.
func (h *hubUpdater) skipUpdate(ctx context.Context, interrupted string) error {
	h.clearBlocker("migration")
	if interrupted != "" {
		h.reportInterrupted(ctx, interrupted)
	} else if h.state.Status != nil {
		state := h.state
		state.Status = nil
		return h.setState(state)
	}
	return nil
}

func (h *hubUpdater) confirmRequirements(ctx context.Context, running string, release branvil.HubRelease) (bool, error) {
	var installed migrationDeclaration
	if err := h.cli(ctx, &installed, "server", "hub-migration"); err != nil {
		return false, err
	}
	manual, err := h.manualUpdate(ctx, running, installed.Version, release)
	if err != nil {
		return false, err
	}
	h.clearBlocker("migration")
	if manual == nil {
		return true, nil
	}
	confirmed, err := manual.Confirmed(h.dir)
	if err != nil || confirmed {
		return confirmed, err
	}
	tickets := make([]string, len(manual.Steps))
	for i, step := range manual.Steps {
		tickets[i] = step.Ticket
	}
	state := h.state
	state.Status = &base.HubUpdateStatus{Kind: "manual", Manual: manual}
	if err := h.setState(state); err != nil {
		return false, err
	}
	h.notice(ctx, release.SHA, "migration", fmt.Sprintf("Manual update required for %s (%s)", manual.Release, strings.Join(tickets, ", ")),
		"complete the work in the tickets, then confirm it on the Hub screen", "")
	return false, nil
}

func (h *hubUpdater) lastFailure() (string, error) {
	text, _, err := base.ReadHostFileIfPresent(filepath.Join(h.dir, "last-failure"))
	return strings.TrimSpace(string(text)), err
}

func (h *hubUpdater) apply(ctx context.Context, sha, workspace, marker, reason, request string, stage *string) error {
	previousFailure, err := h.lastFailure()
	if err != nil {
		return err
	}
	subject, err := h.git(ctx, "show", "-s", "--format=%s", sha)
	if err != nil {
		return err
	}
	if reason != "" {
		subject = base.T(h.language, "cli.server.required_run", "reason", reason, "subject", subject)
	}
	intent := h.state
	intent.Request = request
	intent.Attempt, intent.Result, intent.Status, intent.Failure = sha, "updating", nil, nil
	intent.Cleanup = &updateCleanup{SHA: sha, Workspace: workspace}
	if err := h.setState(intent); err != nil {
		return err
	}
	*stage = "update"
	phase := func(args ...string) {
		if _, err := h.command(ctx, h.current, "", "", append([]string{"server", "hub-phase"}, args...)...); err != nil {
			fmt.Fprintf(h.stderr, "Hub phase notification failed: %v\n", err)
		}
	}
	phase("--phase", "preparing", "--commit", sha, "--subject", subject)
	if _, err := h.git(ctx, "merge", "--ff-only", sha); err != nil {
		phase("--clear")
		h.state.Result = "failed"
		return err
	}
	output, err := h.command(ctx, "sh", "", sha, "scripts/hub-server.sh", "update")
	if err == nil {
		fmt.Fprintln(h.stdout, output)
		h.state.Result = "success"
	} else {
		phase("--clear")
		h.state.Result = "failed"
		failure, readErr := h.lastFailure()
		if readErr != nil {
			return readErr
		}
		if failure == "" || failure == previousFailure {
			failure = err.Error()
		}
		if _, err := os.Stat(marker); err == nil {
			failure += " Interrupted update remains; recovery required."
		}
		h.fail(ctx, sha, *stage, failure, base.T(h.language, "cli.server.update_retry", "command", h.script()+" recover"), "")
	}
	if err := h.save(h.state); err != nil {
		return err
	}
	if _, err := os.Stat(marker); errors.Is(err, fs.ErrNotExist) {
		*stage = "service"
		if err := h.restoreService(ctx); err != nil {
			return err
		}
	}
	if h.state.Result == "success" {
		*stage = "snapshot"
		h.finishSnapshot(ctx, sha)
	}
	return nil
}

func (h *hubUpdater) finishSnapshot(ctx context.Context, sha string) {
	if err := h.tryFinishSnapshot(ctx); err != nil {
		h.blocker(ctx, sha, "snapshot", "Snapshot cleanup failed: "+err.Error(),
			"inspect environment status and environment prune; cleanup will retry automatically while update checks continue", "", 0)
	} else {
		h.clearBlocker("snapshot")
	}
}

func (h *hubUpdater) tryFinishSnapshot(ctx context.Context) (err error) {
	cleanup := h.state.Cleanup
	if cleanup == nil {
		return nil
	}
	if !validCommit(cleanup.SHA) || cleanup.Workspace == "" {
		return errors.New("Missing cleanup revision or workspace")
	}
	lock := filepath.Join(h.dir, "operation")
	if err := os.Mkdir(lock, 0o700); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return nil
		}
		return err
	}
	defer func() { err = errors.Join(err, os.Remove(lock)) }()
	if _, err := os.Stat(filepath.Join(h.dir, "builds", "update-from")); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	source, err := h.activeSource(ctx)
	if err != nil {
		return err
	}
	if filepath.Base(source) == cleanup.SHA {
		var environment updaterEnvironment
		if err := h.cli(ctx, &environment, "environment", "status", "--format", "json", "--workspace", cleanup.Workspace); err != nil {
			return err
		}
		switch snapshot := environment.Snapshot.State; snapshot {
		case "ready":
			if _, err := h.command(ctx, h.current, "", "", "environment", "prune", "--workspace", cleanup.Workspace); err != nil {
				return err
			}
		case "building":
			return nil
		case "missing", "stale", "failed":
			reason := base.T(h.language, "cli.server.snapshot_"+snapshot)
			next := base.T(h.language, "cli.server.snapshot_rebuild")
			if snapshot == "failed" {
				command := h.guildbotics() + " environment build --workspace " + base.ShellJoin(cleanup.Workspace)
				next = base.T(h.language, "cli.server.snapshot_retry", "command", command)
			}
			h.noticeIn(ctx, h.language, cleanup.SHA, "snapshot", reason, next, cleanup.SHA+":snapshot:"+snapshot)
			return nil
		default:
			return errors.New("Snapshot state is unavailable")
		}
	}
	state := h.state
	state.Cleanup = nil
	return h.setState(state)
}
