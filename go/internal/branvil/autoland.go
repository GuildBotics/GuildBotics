package branvil

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"guildbotics/go/internal/branvil/store"
)

const landingInterval = time.Minute

func (a *App) runLanding(ctx context.Context, events *Subscription, previews bool) {
	defer events.Cancel()
	sweep := func(path string) { a.sweepLanding(ctx, path, previews) }
	sweep("")
	nextSweep := time.Now().Add(landingInterval)
	for ctx.Err() == nil {
		wait, cancel := context.WithDeadline(ctx, nextSweep)
		notice, ok := events.Next(wait)
		cancel()
		if ctx.Err() != nil {
			return
		}
		if !ok || !time.Now().Before(nextSweep) {
			sweep("")
			nextSweep = time.Now().Add(landingInterval)
		} else if notice.Reset {
			sweep("")
		} else if notice.Change.Kind == "repo" || previews && notice.Change.Kind == "release" || !previews && slices.Contains([]string{"pull", "check", "verification", "upstream"}, notice.Change.Kind) {
			sweep(notice.Change.Path)
		}
	}
}

func (a *App) sweepLanding(ctx context.Context, path string, previews bool) {
	repos, err := read(a.Store, func(r *store.Reader) ([]Repo, error) {
		if path == "" {
			return store.PrefixAll[Repo](r, store.Repos, nil)
		}
		repo, err := repoByPath(r, path)
		if err != nil {
			return nil, err
		}
		return []Repo{*repo}, nil
	})
	if err != nil {
		slog.Warn("landing repositories", "error", err)
		return
	}
	if previews {
		for _, repo := range repos {
			if repo.RetiredPreviewKey != "" {
				unlock, err := a.upstream.previews.lock(ctx, repo.ID)
				if err != nil {
					return
				}
				err = a.removeRetiredPreviewKey(repo.ID, repo.RetiredPreviewKey)
				unlock()
				if err != nil {
					slog.Warn("preview credential cleanup pending", "repo", repo.ID)
				}
			}
			if repo.PublishPreviews && !repo.Archived && ctx.Err() == nil {
				if err := a.advancePreview(ctx, repo.ID, time.Now(), a.previewHistory); err != nil && ctx.Err() == nil {
					slog.Warn("preview publication", "repository", repo.Path, "error", err)
				}
			}
		}
		return
	}
	notify := true
	for _, repo := range repos {
		if !repo.Archived && ctx.Err() == nil {
			if err := a.sweepRepoLanding(ctx, &repo, &notify); err != nil && ctx.Err() == nil {
				slog.Warn("landing pull requests", "repository", repo.Path, "error", err)
			}
		}
	}
	if err := a.sweepRepairNotices(ctx); err != nil && ctx.Err() == nil {
		slog.Warn("CI repair notice", "error", err)
	}
}

func (a *App) sweepRepoLanding(ctx context.Context, repo *Repo, notify *bool) error {
	if err := a.Locked(ctx, repo.ID, func(ctx context.Context) error {
		current, err := read(a.Store, func(r *store.Reader) (*Repo, error) { return repoByID(r, repo.ID) })
		if err != nil || current.Archived {
			return err
		}
		if err := a.advanceCollections(ctx, current); err != nil {
			slog.Warn("CI collection", "repository", repo.Path, "error", err)
		}
		if err := a.sweepRepairs(ctx, current); err != nil {
			slog.Warn("CI repair sweep", "repository", repo.Path, "error", err)
		}
		return a.advanceRelease(ctx, current, time.Now())
	}); err != nil && ctx.Err() == nil {
		slog.Warn("CI release", "repository", repo.Path, "error", err)
	}
	numbers, err := read(a.Store, func(r *store.Reader) ([]uint64, error) {
		return openPullNumbers(r, idKey(repo.ID))
	})
	if err != nil {
		return err
	}
	// Preserve landing order regardless of the head names in the index.
	slices.Sort(numbers)
	for _, number := range numbers {
		if ctx.Err() != nil {
			break
		}
		if err := a.sweepPullLanding(ctx, repo.ID, number, notify); err != nil {
			slog.Warn("landing pull request", "repository", repo.Path, "number", number, "error", err)
		}
	}
	return nil
}

func (a *App) sweepPullLanding(ctx context.Context, id string, number uint64, notify *bool) error {
	var path string
	var input *mergeInput
	var posted bool
	var upstreamRepo *Repo
	var action string
	err := a.Locked(ctx, id, func(ctx context.Context) error {
		repo, err := read(a.Store, func(r *store.Reader) (*Repo, error) { return repoByID(r, id) })
		if err != nil || repo.Archived {
			return err
		}
		path = repo.Path
		p, err := read(a.Store, func(r *store.Reader) (*Pull, error) { return loadPull(r, repo, number) })
		if err != nil || p.State != "open" || p.Draft {
			return err
		}
		tips, err := a.tips(ctx, repo)
		if err != nil {
			return err
		}
		view, err := a.landingOf(ctx, repo, p, tips)
		if err != nil {
			return err
		}
		if view.Next == "auto_merge" || view.Next == "publishing" && p.Upstream == nil || view.Next == "owner_merge_host" {
			action = view.Next
			upstreamRepo = repo
			input = &mergeInput{Head: view.Head, Base: view.Base}
		}
		body := ""
		if len(view.Conflicts) > 0 && !slices.Contains(view.Told, "conflict") {
			view.Told = append(view.Told, "conflict")
			body = fmt.Sprintf("The head conflicts with the base.\n\nBase: %s (%s)\nHead: %s\n\n%s\n\nMerge %s into the head, resolve the conflicts, and push.",
				p.Base, view.Base, view.Head, strings.Join(view.Conflicts, "\n"), p.Base)
		} else {
			var jobs []string
			for _, check := range view.failedHostChecks {
				key := "host:" + check.Name
				if slices.Contains(view.Told, key) {
					continue
				}
				view.Told = append(view.Told, key)
				line := "- " + check.Name
				if check.URL != nil {
					line += ": " + *check.URL
				}
				jobs = append(jobs, line)
			}
			if len(jobs) > 0 {
				body = fmt.Sprintf("Checks on GitHub failed.\n\nHead: `%s`\n\n%s\n\nPush a head that fixes them. If a failure was intermittent, the owner can re-run it on the host.", view.Head, strings.Join(jobs, "\n"))
			}
		}
		// The record keeps what the CI queue reads of the pair (the jobs
		// the base requires of this head) as well as what was said.
		return a.Store.Write(func(w *store.Writer) error {
			record := landingRecord{view.landingState, view.errorUpstream}
			var saved landingRecord
			found, err := w.Get(store.Landing, itemKey(id, number), &saved)
			if err != nil {
				return err
			}
			if found && saved.Head == record.Head && saved.Base == record.Base {
				// Upstream publication may clear its error while Git is
				// evaluating landing. Keep the transaction's current value.
				record.Error, record.ErrorUpstream = saved.Error, saved.ErrorUpstream
				record.NotifiedAt = saved.NotifiedAt
			}
			if body == "" && found && sameJSON(&saved, &record) {
				return nil
			}
			if body != "" {
				c, err := insertComment(w, pullTarget(p), "branvil", body, nil)
				if err != nil {
					return err
				}
				if err := touchPull(w, repo, number, "", false, c.CreatedAt); err != nil {
					return err
				}
			}
			posted = true
			return w.Put(store.Landing, itemKey(id, number), record)
		})
	})
	if err != nil {
		return err
	}
	if posted {
		a.Events.Publish("pull", path, fmt.Sprint(number))
	}
	if input == nil {
		return nil
	}
	switch action {
	case "publishing":
		_, err = a.publishUpstream(ctx, upstreamRepo, number, *input, true)
	case "owner_merge_host":
		if *notify {
			err = a.notifyUpstreamMerge(ctx, upstreamRepo, number, *input, notify)
		}
	default:
		_, err = a.mergePull(ctx, id, number, mergeRequest{mergeInput: *input}, true)
	}
	if err != nil && slices.Contains([]string{"head_moved", "base_moved", "repo_archived", "not_mergeable"}, appError(err).Code) {
		return nil
	}
	return err
}

// The caller holds the repository lock for the attempted landing.
func (a *App) rememberLandingError(ctx context.Context, repo *Repo, number uint64, input mergeInput, upstream *string, reason error) error {
	failure := appError(reason)
	if slices.Contains([]string{"head_moved", "base_moved", "not_mergeable", "repo_archived"}, failure.Code) {
		return nil
	}

	tips, err := a.tips(ctx, repo)
	if err != nil {
		return err
	}
	message := failure.Error()
	changed, err := write(a.Store, func(w *store.Writer) (bool, error) {
		p, err := loadPull(&w.Reader, repo, number)
		if err != nil || p.State != "open" || upstream != nil && p.Upstream != nil || tips[p.Head] != input.Head || tips[p.Base] != input.Base {
			return false, err
		}
		var v landingRecord
		key := itemKey(repo.ID, number)
		if _, err = w.Get(store.Landing, key, &v); err != nil {
			return false, err
		}
		if v.Head != input.Head {
			v = landingRecord{landingState: landingState{Conflicts: []string{}, RequiredJobs: []string{}, Told: []string{}}}
		}
		v.Repo, v.Number, v.Head, v.Base, v.Error = repo.ID, number, input.Head, input.Base, &message
		v.ErrorUpstream = upstream
		return true, w.Put(store.Landing, key, v)
	})
	if changed && err == nil {
		a.Events.Publish("pull", repo.Path, fmt.Sprint(number))
	}
	return err
}
