package branvil

import (
	"context"
	"encoding/json/jsontext"
	"slices"
	"strconv"

	"guildbotics/go/internal/branvil/store"
)

type pullChecks struct {
	Head            string           `json:"head_sha"`
	Base            string           `json:"base_sha"`
	Behind          *uint64          `json:"behind_by"`
	Conflicts       *[]string        `json:"conflicts"`
	Checks          []CICheck        `json:"checks"`
	Required        *HeadChecks      `json:"required_checks"`
	RequiredNames   []string         `json:"required_names"`
	ChecksExpected  bool             `json:"checks_expected"`
	BaseChecks      uint64           `json:"base_checks"`
	BaseFailure     any              `json:"base_failure"`
	MergeChecks     *jsontext.Value  `json:"merge_checks"`
	PostMergeChecks *postMergeChecks `json:"post_merge_checks"`
}

// postMergeChecks are the checks of a merged pull request's merge commit.
type postMergeChecks struct {
	SHA    string `json:"sha"`
	Branch string `json:"branch"`
	// Pulls are the pull requests whose heads were registered on the
	// receiving branch; empty for a branch's own verification.
	Pulls          []uint64  `json:"pulls"`
	Checks         []CICheck `json:"checks"`
	ChecksExpected bool      `json:"checks_expected"`
	Status         *string   `json:"status"`
}

// postMergeStatus sums up checks: failing, pending or passing; nil without
// any.
func postMergeStatus(checks []CICheck) *string {
	switch {
	case len(checks) == 0:
		return nil
	case slices.ContainsFunc(checks, func(c CICheck) bool {
		return c.Status == "completed" && c.Conclusion != nil &&
			slices.Contains([]string{"failure", "cancelled", "timed_out", "startup_failure"}, *c.Conclusion)
	}):
		return ptr("failing")
	case slices.ContainsFunc(checks, func(c CICheck) bool { return c.Status != "completed" }):
		return ptr("pending")
	}
	return ptr("passing")
}

func (a *App) getPullChecks(ctx context.Context, c *caller, path string, number uint64) (*pullChecks, error) {
	repo, pull, err := a.visiblePull(c, path, number)
	if err != nil {
		return nil, err
	}
	tips, err := a.tips(ctx, repo)
	if err != nil {
		return nil, err
	}
	view := &pullChecks{Head: headOf(pull, tips), Base: tips[pull.Base], Checks: []CICheck{}, RequiredNames: []string{}}
	dir := a.Layout.RepoDir(repo.Path)
	if view.Head != "" && view.Base != "" {
		count, err := a.git.runOK(ctx, dir, "rev-list", "--count", view.Head+".."+view.Base, "--")
		if err != nil {
			return nil, err
		}
		behind, err := strconv.ParseUint(count, 10, 64)
		if err != nil {
			return nil, err
		}
		view.Behind = &behind
		if pull.State == "open" {
			_, files, err := a.git.mergeTree(ctx, dir, view.Base, view.Head, true)
			if err != nil {
				return nil, err
			}
			view.Conflicts = &files
		}
	}
	judgedBase := view.Base
	if pull.Merged {
		judgedBase = ""
		if pull.MergedBase != nil {
			judgedBase = *pull.MergedBase
		}
	}
	if view.Base != "" {
		base, err := a.HeadChecks(ctx, repo, view.Base)
		if err != nil {
			return nil, err
		}
		for i := range base.Checks {
			if base.Checks[i].Recorded() {
				view.BaseChecks++
			}
		}
	}
	if pull.State == "open" {
		if view.BaseFailure, err = a.baseFailure(ctx, repo, pull.Base, view.Base, tips[repo.DefaultBranch]); err != nil {
			return nil, err
		}
	}
	if pull.Merged {
		view.MergeChecks = pull.MergeChecks
		view.PostMergeChecks, err = a.postMergeChecks(ctx, repo, pull, tips)
		return view, err
	}
	head, err := a.displayChecks(ctx, repo, pull, view.Head, judgedBase)
	if err != nil {
		return nil, err
	}
	evaluated, err := a.pullHeadCheckDetails(ctx, repo, pull, view.Head, judgedBase)
	if err != nil {
		return nil, err
	}
	view.Checks, view.Required, view.RequiredNames, view.ChecksExpected = head.Checks, &evaluated.state, evaluated.names, head.ChecksExpected
	a.Estimate(ctx, repo, view.Head, view.Checks)
	return view, a.OrderChecks(view.Checks)
}

// displayChecks are the checks a pull request shows and orders its CI cell
// by: its CI's and, of the head it pushed, its host's.
func (a *App) displayChecks(ctx context.Context, repo *Repo, p *Pull, head, base string) (CIChecks, error) {
	required, err := a.PullRequiredOf(ctx, repo, head, base)
	if err != nil {
		return CIChecks{}, err
	}
	checks := CIChecks{Checks: []CICheck{}, ChecksExpected: len(required.Names) > 0}
	if head != "" {
		if checks, err = a.HeadChecks(ctx, repo, head); err != nil {
			return CIChecks{}, err
		}
		if err := a.Require(ctx, repo, head, &checks, &required); err != nil {
			return CIChecks{}, err
		}
	}
	host, err := publishedChecks(p, head)
	checks.Checks = append(checks.Checks, host...)
	return checks, err
}

func (a *App) postMergeChecks(ctx context.Context, repo *Repo, p *Pull, tips map[string]string) (*postMergeChecks, error) {
	if p.MergeSHA == nil {
		return nil, nil
	}
	sha := *p.MergeSHA
	pulls, err := read(a.Store, func(r *store.Reader) (*[]uint64, error) {
		run, err := GetRun(r, repo.ID, sha)
		if err != nil || run == nil {
			return nil, err
		}
		pulls := []uint64{}
		switch {
		case slices.Contains(run.ProtectedBranches, p.Base):
		case run.Selection != nil:
			for _, selected := range run.Selection.Bases {
				q, err := loadPull(r, repo, selected.Pull)
				if err != nil {
					return nil, err
				}
				if q.Head == p.Base {
					pulls = append(pulls, selected.Pull)
				}
			}
		case slices.Contains(run.Branches, p.Base):
			if pulls, err = openPullsOf(r, repo.ID, p.Base); err != nil {
				return nil, err
			}
		}
		if len(pulls) == 0 && !slices.Contains(run.ProtectedBranches, p.Base) {
			return nil, nil
		}
		return &pulls, nil
	})
	if err != nil || pulls == nil {
		return nil, err
	}
	report, err := a.HeadChecks(ctx, repo, sha)
	if err != nil {
		return nil, err
	}
	a.Estimate(ctx, repo, sha, report.Checks)
	if err := a.OrderChecks(report.Checks); err != nil {
		return nil, err
	}
	var status *string
	if tips[p.Base] == sha {
		status = postMergeStatus(report.Checks)
	}
	return &postMergeChecks{SHA: sha, Branch: p.Base, Pulls: *pulls, Status: status, Checks: report.Checks,
		ChecksExpected: report.ChecksExpected}, nil
}

// CommitChecksView combines the checks of a commit with its verification on main.
type CommitChecksView struct {
	Verification *commitVerification `json:"verification,omitzero"`
	SHA          string              `json:"sha"`
	Checks       CIChecks            `json:",embed"`
}

func (a *App) commitChecks(ctx context.Context, c *caller, path, sha string) (*CommitChecksView, error) {
	commit, err := a.commit(ctx, c, path, sha)
	if err != nil {
		return nil, err
	}
	repo, err := a.visible(c, path)
	if err != nil {
		return nil, err
	}
	var view *CommitChecksView
	err = a.Locked(ctx, repo.ID, func(ctx context.Context) error {
		checks, err := a.HeadChecks(ctx, repo, commit.SHA)
		if err != nil {
			return err
		}
		a.Estimate(ctx, repo, commit.SHA, checks.Checks)
		verification, err := a.verificationForCommit(ctx, repo, commit.SHA)
		if err != nil {
			return err
		}
		view = &CommitChecksView{SHA: commit.SHA, Checks: checks, Verification: verification}
		return a.OrderChecks(checks.Checks)
	})
	return view, err
}

// publishedChecks are the host's checks of the pushed head when head is
// it. The publication view has the complete history, including previous
// heads and reruns.
func publishedChecks(p *Pull, head string) ([]CICheck, error) {
	x, err := publication(p)
	if err != nil || x == nil || deref(x.Pushed) != head {
		return nil, err
	}
	var checks []CICheck
	for _, c := range x.Checks {
		checks = append(checks, CICheck{Name: x.Provider + "/" + c.Name, Status: c.Status, Conclusion: c.Conclusion,
			AttemptID: ptr(x.Provider + "-" + c.ID), DetailsURL: c.URL, Details: c.Summary, ArtifactNames: []string{}})
	}
	if p.State == "open" && (x.ChecksRegisteredBy != nil || !x.ChecksSettled) {
		checks = append(checks, CICheck{Name: x.Provider, Status: "queued",
			Details: ptr("GitHub may still add checks of this commit"), ArtifactNames: []string{}})
	}
	return checks, nil
}
