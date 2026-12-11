package branvil

import (
	"context"
	"slices"
)

// The orders of pull requests: a member's patrol, and the display order by
// remaining work with author replies breaking ties.

// HeadChecks is how the required checks of a head stand.
type HeadChecks string

// The ways required checks stand.
const (
	HeadChecksPassed  HeadChecks = "passed"
	HeadChecksRunning HeadChecks = "running"
	HeadChecksFailed  HeadChecks = "failed"
)

// patrolOrder is the patrol's order: first what has the least left to wait
// for once the member's work is done, and, between the same, a reviewer's
// work, which takes less time than an author's that may need a fix.
func patrolOrder(author, approved bool, checks HeadChecks) uint64 {
	switch {
	// The pull request does not wait on this reviewer.
	case !author && approved:
		return 8
	// Nothing: the approval puts it in the queue.
	case !author && checks == HeadChecksPassed:
		return 1
	// An answer leaves the checks; a fix, a review and the checks.
	case author && approved && checks != HeadChecksFailed:
		return 2
	case !author && checks == HeadChecksRunning:
		return 3
	// The rest leave a review and the checks after the author's work.
	case author && approved:
		return 4
	case author && checks != HeadChecksFailed:
		return 5
	case author:
		return 6
	}
	// The author's fix first.
	return 7
}

// readinessOrder is a pull request's place by what is left before it lands:
// its stage from the landing's next step and blocker codes, then whether a
// statement waits on its author, then ci (its checks' state).
func readinessOrder(next string, blockers []string, required HeadChecks, ci uint64) [3]uint64 {
	has := func(codes ...string) bool {
		return slices.ContainsFunc(codes, func(code string) bool { return slices.Contains(blockers, code) })
	}
	var stage uint64
	switch {
	case has("draft"):
		stage = 6
	case slices.Contains([]string{"following", "owner_merge_host", "auto_merge", "owner_merge"}, next):
		stage = 0
	case slices.Contains([]string{"publishing", "owner_publish", "host_checks"}, next):
		stage = 1
	case next != "conditions":
		stage = 5
	case has("conflict", "host_failed", "already_in_base", "publish_requirements", "public_text_missing",
		"public_text_hub_links") || required == HeadChecksFailed:
		stage = 5
	case has("approvals", "required_removal"):
		stage = 4
	case has("head_checks"):
		stage = 3
	default:
		stage = 2
	}
	var waits uint64
	if has("unanswered") {
		waits = 1
	}
	return [3]uint64{stage, waits, ci}
}

// readinessRank is p's readiness order: an open pull request's place by
// what is left before it lands.
func (a *App) readinessRank(ctx context.Context, repo *Repo, p *Pull, tips map[string]string) ([3]uint64, error) {
	if p.State != "open" {
		return [3]uint64{7, 0, 0}, nil
	}
	view, err := a.pullView(ctx, repo, p, tips)
	if err != nil || view.Landing == nil {
		return [3]uint64{7, 0, 0}, err
	}
	landing := view.Landing
	head, base := headOf(p, tips), baseOf(p, tips)
	checks, err := a.displayChecks(ctx, repo, p, head, base)
	if err != nil {
		return [3]uint64{}, err
	}
	required, err := a.PullRequiredOf(ctx, repo, head, base)
	if err != nil {
		return [3]uint64{}, err
	}
	codes := make([]string, len(landing.Blockers))
	for i, b := range landing.Blockers {
		codes[i] = b.Code
	}
	return readinessOrder(landing.Next, codes, headChecksOf(required.Names, checks.Checks), ciRank(&checks)), nil
}

// ciRank is how a pull request's checks stand in its readiness order: a
// failure, checks expected and not there yet, checks running, or none of
// these.
func ciRank(checks *CIChecks) uint64 {
	switch {
	case slices.ContainsFunc(checks.Checks, func(c CICheck) bool {
		return c.Status == "completed" && c.Conclusion != nil &&
			slices.Contains([]string{"failure", "cancelled", "timed_out", "startup_failure"}, *c.Conclusion)
	}):
		return 3
	case len(checks.Checks) == 0 && checks.ChecksExpected:
		return 2
	case slices.ContainsFunc(checks.Checks, func(c CICheck) bool { return c.Status != "completed" }):
		return 1
	}
	return 0
}
