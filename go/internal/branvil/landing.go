package branvil

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/runner/ci"
)

type landingState struct {
	Repo         string   `json:"repo"`
	Number       uint64   `json:"number"`
	Head         string   `json:"head_sha"`
	Base         string   `json:"base_sha"`
	Conflicts    []string `json:"conflicts"`
	RequiredJobs []string `json:"required_jobs"`
	Told         []string `json:"told"`
	NotifiedAt   *string  `json:"notified_at"`
	Error        *string  `json:"error"`
}

type landingRecord struct {
	landingState
	ErrorUpstream *string `json:"error_upstream,omitempty"`
}

type landingView struct {
	landingState
	Blockers      []landingReason `json:"blockers"`
	Met           []landingReason `json:"met"`
	Next          string          `json:"next"`
	HostURL       *string         `json:"host_url"`
	NextDetail    *string         `json:"next_detail"`
	errorUpstream *string
	tree          string
	checks        HeadChecks
	// requiredChecks are the required checks that decided checks.
	requiredChecks []CICheck
}

type heldView struct {
	Number   uint64  `json:"number"`
	Assignee *string `json:"assignee"`
}

type landingReason struct {
	Held     *heldView `json:"held"`
	Count    *uint64   `json:"count,omitzero"`
	Required *uint64   `json:"required,omitzero"`
	Code     string    `json:"code"`
	Message  string    `json:"message"`
	Jobs     []string  `json:"jobs"`
	Files    []string  `json:"files"`
}

func (v *landingView) condition(met bool, code, message string) *landingReason {
	reason := landingReason{Code: code, Message: message, Jobs: []string{}, Files: []string{}}
	if met {
		v.Met = append(v.Met, reason)
		return &v.Met[len(v.Met)-1]
	}
	v.Blockers = append(v.Blockers, reason)
	return &v.Blockers[len(v.Blockers)-1]
}

func (a *App) evaluateLanding(ctx context.Context, repo *Repo, p *Pull, tips map[string]string, approvals uint64, unanswered bool) (*landingView, error) {
	head, baseSHA := tips[p.Head], tips[p.Base]
	v := &landingView{Blockers: []landingReason{}, Met: []landingReason{}, Next: "conditions"}
	v.landingState = landingState{Repo: repo.ID, Number: p.Number, Head: head, Base: baseSHA,
		Conflicts: []string{}, RequiredJobs: []string{}, Told: []string{}}
	var saved landingRecord
	found, err := read(a.Store, func(r *store.Reader) (bool, error) {
		return r.Get(store.Landing, itemKey(repo.ID, p.Number), &saved)
	})
	if err != nil {
		return nil, err
	}
	if found && saved.Head == head {
		v.Told, v.NotifiedAt = saved.Told, saved.NotifiedAt
		if saved.Base == baseSHA && (saved.ErrorUpstream == nil ||
			repo.Upstream != nil && p.Base == repo.DefaultBranch && *saved.ErrorUpstream == repo.Upstream.Repository) {
			v.Error, v.errorUpstream = saved.Error, saved.ErrorUpstream
		}
	}
	if repo.HoldWhileFailing {
		held, err := read(a.Store, func(r *store.Reader) (*Ticket, error) { return heldRepair(r, repo, p) })
		if err != nil {
			return nil, err
		}
		if ticket := a.repairView(repo, held); ticket != nil {
			assignee := "unassigned"
			if ticket.Assignee != nil {
				assignee = *ticket.Assignee
			}
			v.condition(false, "held", fmt.Sprintf("Repair #%d; assignee: %s.", ticket.Number, assignee)).Held = &heldView{ticket.Number, ticket.Assignee}
		}
		if p.Base != repo.DefaultBranch {
			repair, err := read(a.Store, func(r *store.Reader) (bool, error) { return repairIsPull(r, p) })
			if err != nil {
				return nil, err
			}
			if !repair {
				failure, err := a.baseFailure(ctx, repo, p.Base, baseSHA, tips[repo.DefaultBranch])
				if err != nil {
					return nil, err
				}
				if failure != nil {
					var jobs []string
					for _, job := range failure.FailedJobs {
						jobs = append(jobs, job.Name)
					}
					reason := v.condition(false, "base_checks_failed", fmt.Sprintf("Required checks on %s failed: %s.", p.Base, strings.Join(jobs, ", ")))
					reason.Jobs = jobs
					if t := failure.Repair; t != nil {
						reason.Held = &heldView{t.Number, t.Assignee}
					}
				}
			}
		}
	}
	switch {
	case p.Draft:
		v.condition(false, "draft", "The pull request is a draft.")
	default:
		v.condition(true, "draft", "The pull request is ready for review.")
	}
	dir := a.Layout.RepoDir(repo.Path)
	if head == "" || baseSHA == "" {
		v.condition(false, "checking", "The current head or base does not exist.")
	} else {
		tree, conflicts, err := a.git.mergeTree(ctx, dir, baseSHA, head, false)
		if err != nil {
			return nil, err
		}
		unrelated := tree == "" && len(conflicts) == 0
		if unrelated {
			// Unrelated histories may still have useful conflict paths
			// to display. The strict result still disallows landing.
			_, conflicts, err = a.git.mergeTree(ctx, dir, baseSHA, head, true)
			if err != nil {
				return nil, err
			}
		}
		v.tree, v.Conflicts = tree, conflicts
		switch {
		case unrelated:
			v.condition(false, "conflict", errNoMergeBase().Message).Files = conflicts
		case len(conflicts) > 0 || tree == "":
			v.condition(false, "conflict", "The head conflicts with the base.").Files = conflicts
		default:
			oldTree, err := a.git.runOK(ctx, dir, "rev-parse", baseSHA+"^{tree}")
			if err != nil {
				return nil, err
			}
			if tree == oldTree {
				v.condition(false, "already_in_base", "The head adds nothing to the base.")
			} else {
				v.condition(true, "conflict", "The head merges into the base cleanly.")
			}
		}
	}
	required, err := a.PullRequiredOf(ctx, repo, head, baseSHA)
	if err != nil {
		return nil, err
	}
	// Kept even when a branch is gone, as the queue reads it: a gone base
	// requires the unmet `pipeline` check.
	v.RequiredJobs = required.Names
	evaluated := evaluatedChecks{state: HeadChecksRunning, jobs: required.Names, names: required.Names}
	if head != "" {
		if evaluated, err = a.evaluateHeadChecks(ctx, repo, p, head, &required); err != nil {
			return nil, err
		}
	}
	v.checks, v.requiredChecks = evaluated.state, evaluated.checks
	if passed := head != "" && evaluated.state == HeadChecksPassed; passed {
		v.condition(true, "head_checks", "Required head checks succeeded.").Jobs = evaluated.jobs
	} else {
		v.condition(false, "head_checks", fmt.Sprintf("Required head checks have not succeeded: %s.",
			strings.Join(evaluated.names, ", "))).Jobs = evaluated.jobs
	}
	unaccepted, err := a.unacceptedRemovals(p, head, required.Removed)
	if err != nil {
		return nil, err
	}
	if len(unaccepted) > 0 {
		v.condition(false, "required_removal", fmt.Sprintf("Removing required checks needs the owner's approval of %s: %s.",
			head, strings.Join(unaccepted, ", "))).Jobs = unaccepted
	}
	reason := v.condition(approvals >= repo.RequiredApprovals, "approvals",
		fmt.Sprintf("Approvals of %s: %d / %d required.", head, approvals, repo.RequiredApprovals))
	reason.Count, reason.Required = &approvals, &repo.RequiredApprovals
	if unanswered {
		v.condition(false, "unanswered", "A statement awaits the author's answer.")
	} else {
		v.condition(true, "unanswered", "No statement awaits the author's answer.")
	}
	if repo.Upstream != nil && p.Base == repo.DefaultBranch {
		return v, a.upstreamLanding(repo, p, v)
	}
	v.Next, v.NextDetail = nextLanding(repo, p, v, nil, followingView{})
	return v, nil
}

// mergeTree returns Git's merge result and its conflict paths. When the
// branches have unrelated histories, Git reports a conflict without a tree.
func (g *Git) mergeTree(ctx context.Context, dir, baseSHA, head string, inspectUnrelated bool) (string, []string, error) {
	args := []string{"merge-tree", "--write-tree", "--name-only", "--no-messages", "-z"}
	if inspectUnrelated {
		args = append(args, "--allow-unrelated-histories")
	}
	result, err := g.run(ctx, dir, append(args, baseSHA, head)...)
	if err != nil {
		return "", nil, err
	}
	fields := bytes.Split(result.Stdout, []byte{0})
	conflicts := []string{}
	if !result.Truncated {
		switch result.Status {
		case 0:
			return strings.TrimSpace(string(fields[0])), conflicts, nil
		case 1:
			for _, field := range fields[1:] {
				if len(field) == 0 {
					break
				}
				conflicts = append(conflicts, base.UTF8Lossy(field))
			}
			slices.Sort(conflicts)
			return "", slices.Compact(conflicts), nil
		case 128:
			if strings.Contains(result.Stderr, "refusing to merge unrelated histories") {
				return "", conflicts, nil
			}
		}
	}
	return "", nil, errInternal(fmt.Sprintf("git merge-tree failed: %s", result.Stderr))
}

// landingChecks is how the required checks of p's head stand against base.
func (a *App) landingChecks(ctx context.Context, repo *Repo, p *Pull, head, base string) (HeadChecks, error) {
	evaluated, err := a.pullHeadCheckDetails(ctx, repo, p, head, base)
	return evaluated.state, err
}

// evaluatedChecks are the required checks of a head: how they stand, the
// jobs still to pass, the required names and their checks.
type evaluatedChecks struct {
	state  HeadChecks
	jobs   []string
	names  []string
	checks []CICheck
}

func (a *App) pullHeadCheckDetails(ctx context.Context, repo *Repo, p *Pull, head, base string) (evaluatedChecks, error) {
	required, err := a.PullRequiredOf(ctx, repo, head, base)
	if err != nil {
		return evaluatedChecks{}, err
	}
	return a.evaluateHeadChecks(ctx, repo, p, head, &required)
}

func (a *App) evaluateHeadChecks(ctx context.Context, repo *Repo, p *Pull, head string, required *PullRequired) (evaluatedChecks, error) {
	checks := CIChecks{Checks: []CICheck{}}
	if head != "" {
		var err error
		if checks, err = a.HeadChecks(ctx, repo, head); err != nil {
			return evaluatedChecks{}, err
		}
	}
	return a.evaluateChecks(ctx, repo, p, head, required, checks)
}

// importedMergeChecks are the forwarded head's checks when its merge on the
// host is imported; nil when its checks from before main's verification
// were not kept.
func (a *App) importedMergeChecks(ctx context.Context, repo *Repo, p *Pull, head, base string) (*mergeChecks, error) {
	checks, err := a.headChecksBeforeVerification(ctx, repo, head)
	if err != nil || checks == nil {
		return nil, err
	}
	required, err := a.PullRequiredOf(ctx, repo, head, base)
	if err != nil {
		return nil, err
	}
	evaluated, err := a.evaluateChecks(ctx, repo, p, head, &required, *checks)
	if err != nil {
		return nil, err
	}
	snapshot := []MergeCheck{}
	for i := range evaluated.checks {
		snapshot = append(snapshot, evaluated.checks[i].MergeCheck())
	}
	return &mergeChecks{Source: "upstream_merge", RequiredChecks: string(evaluated.state), Head: head, Base: base,
		Checks: snapshot}, nil
}

func (a *App) evaluateChecks(ctx context.Context, repo *Repo, p *Pull, head string, required *PullRequired, checks CIChecks) (evaluatedChecks, error) {
	repair, err := read(a.Store, func(r *store.Reader) (bool, error) { return repairIsPull(r, p) })
	if err != nil {
		return evaluatedChecks{}, err
	}
	if head != "" {
		if err := a.Require(ctx, repo, head, &checks, required); err != nil {
			return evaluatedChecks{}, err
		}
	}
	names := append([]string{}, required.Names...)
	if repair {
		for _, c := range checks.Checks {
			names = append(names, c.Name)
		}
	}
	waiting := repair && (!checks.RunRegistered || slices.ContainsFunc(checks.Checks, func(c CICheck) bool { return byPaths(&c) }))
	state := HeadChecksRunning
	if !waiting {
		state = headChecksOf(names, checks.Checks)
	}
	var kept []CICheck
	for _, c := range checks.Checks {
		if slices.Contains(names, c.Name) {
			kept = append(kept, c)
		}
	}
	return evaluatedChecks{state, missingHeadChecks(names, checks.Checks, repair), names, kept}, nil
}

// byPaths is whether c's result came from its paths: skipped by them or
// reused by their contents.
func byPaths(c *CICheck) bool {
	return c.PathSkip != nil || c.ReusedFrom != nil && c.ReusedFrom.Basis == ci.BasisPaths
}

// missingHeadChecks are the names, each once, whose checks have not passed
// on the head; a repair also runs those whose result came from paths.
func missingHeadChecks(names []string, checks []CICheck, repair bool) []string {
	jobs := []string{}
	for _, name := range names {
		i := slices.IndexFunc(checks, func(c CICheck) bool { return c.Name == name })
		if (i < 0 || checks[i].Status != "completed" || !checks[i].HeadSatisfied() || repair && byPaths(&checks[i])) &&
			!slices.Contains(jobs, name) {
			jobs = append(jobs, name)
		}
	}
	return jobs
}

// headChecksOf is how the checks named names stand.
func headChecksOf(names []string, checks []CICheck) HeadChecks {
	find := func(name string) *CICheck {
		if i := slices.IndexFunc(checks, func(c CICheck) bool { return c.Name == name }); i >= 0 {
			return &checks[i]
		}
		return nil
	}
	state := HeadChecksPassed
	for _, name := range names {
		switch c := find(name); {
		case c != nil && c.Status == "completed" && !c.HeadSatisfied():
			return HeadChecksFailed
		case c == nil || c.Status != "completed":
			state = HeadChecksRunning
		}
	}
	return state
}

// unacceptedRemovals are the removals no owner accepted by approving
// exactly this head. Only such an approval lets a pull request remove a
// check its base requires, and only the checks it was removing then: the
// base can make it remove more later.
func (a *App) unacceptedRemovals(p *Pull, head string, removed []string) ([]string, error) {
	if len(removed) == 0 {
		return nil, nil
	}
	return read(a.Store, func(r *store.Reader) ([]string, error) {
		reviews, err := reviewsOf(r, p)
		if err != nil {
			return nil, err
		}
		var accepted []string
		for _, state := range reviewStates(p, reviews, head) {
			if !state.approves() {
				continue
			}
			var m Member
			found, err := r.Get(store.Members, memberKey(state.Member), &m)
			if err != nil {
				return nil, err
			}
			if !found || m.Kind != MemberOwner {
				continue
			}
			for i := len(reviews) - 1; i >= 0; i-- {
				x := reviews[i]
				if fold(x.Author) == fold(state.Member) && x.Verdict == "approve" && x.Commit == head {
					accepted = append(accepted, x.AcceptedRemovals...)
					break
				}
			}
		}
		var out []string
		for _, name := range removed {
			if !slices.Contains(accepted, name) {
				out = append(out, name)
			}
		}
		return out, nil
	})
}
