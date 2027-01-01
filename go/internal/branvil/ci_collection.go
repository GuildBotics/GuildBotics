package branvil

import (
	"context"
	"slices"
	"strings"

	"guildbotics/go/internal/branvil/store"
)

type baseFailureView struct {
	Branch     string            `json:"branch"`
	SHA        string            `json:"sha"`
	FailedJobs []failedJob       `json:"failed_jobs"`
	Repair     *repairTicketView `json:"repair"`
}

func collecting(r *store.Reader, repo *Repo, p *Pull) (bool, error) {
	if p.Base != repo.DefaultBranch || p.Head == repo.DefaultBranch {
		return false, nil
	}
	ticket, err := openRepair(r, repo.ID, p.Head)
	if err != nil || ticket != nil {
		return ticket != nil, err
	}
	key, ok := strings.CutPrefix(p.Head, "ticket/")
	if !p.Draft || !ok {
		return false, nil
	}
	number, ok := parseNumber(key)
	if !ok {
		return false, nil
	}
	refs, err := r.PrefixRaw(store.IxTicketRefs, ticketRefsPrefix(ItemID{repo.ID, number}, "parent"), nil, 1)
	return len(refs) > 0, err
}

func (a *App) collectionOutcome(ctx context.Context, repo *Repo, sha, main string) (HeadChecks, []failedJob, error) {
	required, err := a.PullRequiredOf(ctx, repo, sha, main)
	if err != nil {
		return "", nil, err
	}
	report, err := a.HeadChecks(ctx, repo, sha)
	if err != nil {
		return "", nil, err
	}
	if err := a.Require(ctx, repo, sha, &report, &required); err != nil {
		return "", nil, err
	}
	failures := []failedJob{}
	for _, c := range report.Checks {
		if slices.Contains(required.Names, c.Name) && c.Status == "completed" && !c.HeadSatisfied() {
			failures = append(failures, failedJob{c.Name, c.AttemptID, c.Details})
		}
	}
	slices.SortFunc(failures, func(a, b failedJob) int { return strings.Compare(a.Name, b.Name) })
	return headChecksOf(required.Names, report.Checks), failures, nil
}

func (a *App) baseFailure(ctx context.Context, repo *Repo, branch, sha, main string) (*baseFailureView, error) {
	if branch == repo.DefaultBranch || sha == "" {
		return nil, nil
	}
	var prior *verification
	var ticket *Ticket
	ok, err := read(a.Store, func(r *store.Reader) (bool, error) {
		p, err := openPull(r, repo, branch, repo.DefaultBranch)
		if err != nil || p == nil {
			return false, err
		}
		ok, err := collecting(r, repo, p)
		if err != nil || !ok {
			return false, err
		}
		ticket, err = openRepair(r, repo.ID, branch)
		if err != nil {
			return false, err
		}
		prior, err = verificationOf(r, repo.ID, branch)
		return true, err
	})
	if err != nil || !ok {
		return nil, err
	}
	state, jobs, err := a.collectionOutcome(ctx, repo, sha, main)
	if err != nil {
		return nil, err
	}
	switch state {
	case HeadChecksFailed:
	case HeadChecksRunning:
		if prior == nil || prior.State != "failed" {
			return nil, nil
		}
		sha, jobs = prior.SHA, prior.FailedJobs
	default:
		return nil, nil
	}
	return &baseFailureView{branch, sha, jobs, a.repairView(repo, ticket)}, nil
}

func (a *App) advanceCollections(ctx context.Context, repo *Repo) error {
	branches, err := read(a.Store, func(r *store.Reader) ([]string, error) {
		pulls, err := openPullsOfRepo(r, repo)
		if err != nil {
			return nil, err
		}
		var branches []string
		for i := range pulls {
			p := &pulls[i]
			ok, err := collecting(r, repo, p)
			if err != nil {
				return nil, err
			}
			if ok {
				branches = append(branches, p.Head)
			}
		}
		return branches, nil
	})
	if err != nil || len(branches) == 0 {
		return err
	}
	tips, err := a.git.branchTips(ctx, a.Layout.RepoDir(repo.Path))
	if err != nil {
		return err
	}
	for _, branch := range branches {
		if sha := tips[branch]; sha != "" {
			if err := a.observeCollection(ctx, repo, branch, sha, tips[repo.DefaultBranch]); err != nil {
				return err
			}
		}
	}
	return nil
}

func (a *App) observeCollection(ctx context.Context, repo *Repo, branch, sha, main string) error {
	state, jobs, err := a.collectionOutcome(ctx, repo, sha, main)
	if err != nil || state == HeadChecksRunning {
		return err
	}
	var ready []startable
	closed, err := write(a.Store, func(w *store.Writer) ([]ItemID, error) {
		prior, err := verificationOf(&w.Reader, repo.ID, branch)
		if err != nil {
			return nil, err
		}
		status, at := "passed", now()
		if state == HeadChecksFailed {
			status = "failed"
		}
		if prior != nil && prior.SHA == sha && prior.State == status && sameJSON(prior.FailedJobs, jobs) {
			return nil, nil
		}
		v := &verification{SHA: sha, State: status, StartedAt: at, FinishedAt: &at, FailedJobs: jobs}
		if prior != nil {
			v.FailingSince, v.LastVerified = prior.FailingSince, prior.LastVerified
		}
		var closed []ItemID
		if status == "failed" {
			if v.FailingSince == nil {
				v.FailingSince = &sha
			}
			if err := recordRepair(w, repo.ID, branch, v); err != nil {
				return nil, err
			}
		} else {
			v.FailingSince, v.LastVerified = nil, &verifiedCommit{sha, at}
			closed, err = closeRepairs(w, repo, branch, sha)
			if err == nil {
				ready, err = startableAfter(&w.Reader, a.BaseURL, closed...)
			}
			if err != nil {
				return nil, err
			}
		}
		return closed, w.Put(store.CIVerifications, verificationKey(repo.ID, branch), v)
	})
	if err != nil {
		return err
	}
	a.notifyStartable(ready)
	a.publishRepairChanges(repo, closed...)
	return nil
}
