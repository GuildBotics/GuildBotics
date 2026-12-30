package branvil

import (
	"context"
	"encoding/json/jsontext"
	"slices"
	"strconv"
	"strings"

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
	Verification *commitVerification `json:"verification,omitzero"`
	SHA          string              `json:"sha"`
	Branch       string              `json:"branch"`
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
	return a.checksForPull(ctx, repo, pull)
}

func (a *App) checksForPull(ctx context.Context, repo *Repo, pull *Pull) (*pullChecks, error) {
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
		if post := view.PostMergeChecks; err == nil && post != nil {
			err = a.prepareChecks(repo.ID, post.Checks)
		}
		return view, err
	}
	evaluated, err := a.pullHeadCheckDetails(ctx, repo, pull, view.Head, view.Base)
	if err != nil {
		return nil, err
	}
	head, err := displayChecks(pull, view.Head, evaluated.report)
	if err != nil {
		return nil, err
	}
	view.Checks, view.Required, view.RequiredNames, view.ChecksExpected = head.Checks, &evaluated.state, evaluated.names, head.ChecksExpected
	return view, a.prepareChecks(repo.ID, view.Checks)
}

// displayChecks adds host checks only after evaluating the local required checks.
func displayChecks(p *Pull, head string, checks CIChecks) (CIChecks, error) {
	host, err := publishedChecks(p, head)
	checks.Checks = append(checks.Checks, host...)
	return checks, err
}

func (v commitVerification) postMergeStatus() *string {
	mark := deref(v.Mark)
	if v.CoveredBy != nil {
		mark = v.CoveredBy.Mark
	}
	switch mark {
	case "verified":
		return ptr("passing")
	case "failed":
		return ptr("failing")
	default:
		return ptr("pending")
	}
}

// A fast-forward can put the previous main tip on a second parent.
// Main tips are ancestors of each other, so topological order visits
// their verification sources newest first, even with skewed commit dates.
func (h *verificationHistory) activeVerifications(ctx context.Context, a *App, repo *Repo) (map[string]commitVerification, error) {
	if h.tip == "" {
		return nil, nil
	}
	revision := h.tip
	if v := h.current; v != nil && v.LastVerified != nil {
		if v.LastVerified.SHA == h.tip {
			return nil, nil
		}
		revision = v.LastVerified.SHA + ".." + h.tip
	}
	text, err := a.git.runOK(ctx, a.Layout.RepoDir(repo.Path), "rev-list", "--topo-order", revision, "--")
	if err != nil {
		return nil, err
	}
	return read(a.Store, func(r *store.Reader) (map[string]commitVerification, error) {
		active := map[string]commitVerification{}
		var nearest *verificationSource
		for _, sha := range strings.Fields(text) {
			v, err := h.at(r, repo, sha, &nearest)
			if err != nil {
				return nil, err
			}
			if *v.postMergeStatus() != "passing" {
				active[sha] = v
			}
		}
		return active, nil
	})
}

// Keep historical evidence separate from the live warning on a card.
func (a *App) mergeVerification(ctx context.Context, repo *Repo, sha string) (*commitVerification, *string, error) {
	h, err := a.verificationHistory(ctx, repo)
	if err != nil {
		return nil, nil, err
	}
	active, err := h.activeVerifications(ctx, a, repo)
	if err != nil {
		return nil, nil, err
	}
	if v, ok := active[sha]; ok {
		return &v, v.postMergeStatus(), nil
	}
	if h.current == nil || h.current.LastVerified == nil {
		return nil, nil, nil
	}
	last := h.current.LastVerified.SHA
	var newer []string
	if sha != last {
		text, err := a.git.runOK(ctx, a.Layout.RepoDir(repo.Path), "rev-list", "--ancestry-path", "--topo-order", "--reverse", sha+".."+last, "--")
		if err != nil || text == "" {
			return nil, nil, err
		}
		newer = strings.Fields(text)
	}
	v, err := h.verificationAt(a, repo, sha, newer)
	if err != nil {
		return nil, nil, err
	}
	if status := v.postMergeStatus(); *status == "passing" {
		return v, status, nil
	}
	return v, nil, nil
}

func (a *App) postMergeChecks(ctx context.Context, repo *Repo, p *Pull, tips map[string]string) (*postMergeChecks, error) {
	if p.MergeSHA == nil {
		return nil, nil
	}
	sha := *p.MergeSHA
	if p.Base == repo.DefaultBranch {
		v, status, err := a.mergeVerification(ctx, repo, sha)
		if err != nil {
			return nil, err
		}
		if v != nil {
			post := &postMergeChecks{SHA: sha, Branch: p.Base, Pulls: []uint64{}, Checks: []CICheck{}, Verification: v, Status: status}
			if v.CoveredBy != nil || deref(v.Mark) == "waiting" {
				return post, nil
			}
			report, err := a.HeadChecks(ctx, repo, sha)
			if err != nil {
				return nil, err
			}
			post.Checks, post.ChecksExpected = report.Checks, report.ChecksExpected
			return post, nil
		}
	}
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
		verification, err := a.verificationForCommit(ctx, repo, commit.SHA)
		if err != nil {
			return err
		}
		view = &CommitChecksView{SHA: commit.SHA, Checks: checks, Verification: verification}
		return a.prepareChecks(repo.ID, checks.Checks)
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
