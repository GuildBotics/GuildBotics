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

func (a *App) runLanding(ctx context.Context, events *Subscription) {
	defer events.Cancel()
	a.sweepLanding(ctx, "")
	nextSweep := time.Now().Add(landingInterval)
	for ctx.Err() == nil {
		wait, cancel := context.WithDeadline(ctx, nextSweep)
		notice, ok := events.Next(wait)
		cancel()
		if ctx.Err() != nil {
			return
		}
		if !ok || !time.Now().Before(nextSweep) {
			a.sweepLanding(ctx, "")
			nextSweep = time.Now().Add(landingInterval)
		} else if notice.Reset {
			a.sweepLanding(ctx, "")
		} else if slices.Contains([]string{"repo", "pull", "check", "verification", "upstream"}, notice.Change.Kind) {
			a.sweepLanding(ctx, notice.Change.Path)
		}
	}
}

func (a *App) sweepLanding(ctx context.Context, path string) {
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
	for _, repo := range repos {
		if !repo.Archived && ctx.Err() == nil {
			if err := a.sweepRepoLanding(ctx, &repo); err != nil && ctx.Err() == nil {
				slog.Warn("landing pull requests", "repository", repo.Path, "error", err)
			}
		}
	}
}

func (a *App) sweepRepoLanding(ctx context.Context, repo *Repo) error {
	pulls, err := read(a.Store, func(r *store.Reader) ([]Pull, error) {
		return store.PrefixAll[Pull](r, store.Pulls, idKey(repo.ID))
	})
	if err != nil {
		return err
	}
	for _, p := range pulls {
		if p.State != "open" || p.Draft || ctx.Err() != nil {
			continue
		}
		err := a.sweepPullLanding(ctx, repo.ID, p.Number)
		if err != nil {
			slog.Warn("landing pull request", "repository", repo.Path, "number", p.Number, "error", err)
		}
	}
	return nil
}

func (a *App) sweepPullLanding(ctx context.Context, id string, number uint64) error {
	var path string
	var input *mergeInput
	var posted bool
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
		var approved uint64
		var awaiting bool
		err = a.Store.Read(func(r *store.Reader) error {
			reviews, err := reviewsOf(r, p)
			if err != nil {
				return err
			}
			approved = approvals(reviewStates(p, reviews, tips[p.Head]))
			messages, err := unanswered(r, p, a.pullURL(repo.Path, number))
			awaiting = len(messages) > 0
			return err
		})
		if err != nil {
			return err
		}
		view, err := a.evaluateLanding(ctx, repo, p, tips, approved, awaiting)
		if err != nil {
			return err
		}
		if view.Next == "auto_merge" {
			input = &mergeInput{Head: view.Head, Base: view.Base}
		}
		conflict := len(view.Conflicts) > 0 && !slices.Contains(view.Told, "conflict")
		if conflict {
			view.Told = append(view.Told, "conflict")
		}
		// The record keeps what the CI queue reads of the pair (the jobs
		// the base requires of this head) as well as what was said.
		return a.Store.Write(func(w *store.Writer) error {
			var saved landingState
			found, err := w.Get(store.Landing, itemKey(id, number), &saved)
			if err != nil || !conflict && found && sameJSON(&saved, &view.landingState) {
				return err
			}
			if conflict {
				body := fmt.Sprintf("The head conflicts with the base.\n\nBase: %s (%s)\nHead: %s\n\n%s\n\nMerge %s into the head, resolve the conflicts, and push.",
					p.Base, view.Base, view.Head, strings.Join(view.Conflicts, "\n"), p.Base)
				c, err := insertComment(w, pullTarget(p), "branvil", body, nil)
				if err != nil {
					return err
				}
				if err := touchPull(w, repo, number, "", false, c.CreatedAt); err != nil {
					return err
				}
			}
			posted = true
			return w.Put(store.Landing, itemKey(id, number), view.landingState)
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
	_, err = a.mergePull(ctx, id, number, *input, true)
	if err != nil && slices.Contains([]string{"head_moved", "base_moved", "repo_archived", "not_mergeable"}, appError(err).Code) {
		return nil
	}
	return err
}
