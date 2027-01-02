package branvil

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/runner/ci"
)

// prio is one priority test's write transaction on repo_1's records.
type prio struct {
	t *testing.T
	w *store.Writer
}

// prioTest runs f in one write transaction of a new store.
func prioTest(t *testing.T, f func(p *prio)) {
	ciStore(t, func(w *store.Writer) error {
		f(&prio{t, w})
		return nil
	})
}

func (p *prio) ok(err error) {
	p.t.Helper()
	if err != nil {
		p.t.Fatal(err)
	}
}

// repo stores repo_1, requiring approvals, with release protected.
func (p *prio) repo(approvals uint64) { putCIRepo(p.t, p.w, approvals, "release") }

// required records what the base requires of pull 1 at head, as the
// landing sweep does.
func (p *prio) required(head string, names ...string) {
	p.ok(p.w.Put(store.Landing, itemKey("repo_1", 1), landingState{Repo: "repo_1", Number: 1, Head: head,
		Base: "base", Conflicts: []string{}, RequiredJobs: names, Told: []string{}}))
}

// pull opens pull request number from head into main.
func (p *prio) pull(number uint64, head string, draft bool) *Pull {
	x := &Pull{Repo: "repo_1", Number: number, Title: head, State: "open", Draft: draft, Author: "author",
		Head: head, Base: "main", Reviewers: []string{}, Tickets: []TicketLink{}, Labels: []string{},
		ReviewedBy: []string{}, CreatedAt: ciT0, UpdatedAt: ciT0, Revision: 1}
	p.savePull(nil, x)
	return x
}

func (p *prio) savePull(old, x *Pull) {
	var oldIndex []ixEntry
	if old != nil {
		oldIndex = pullIndex(old)
	}
	p.ok(putIndexed(p.w, store.Pulls, itemKey(x.Repo, x.Number), oldIndex, x, pullIndex(x)))
}

// changed saves x as edit leaves it.
func (p *prio) changed(x *Pull, edit func(*Pull)) {
	next := *x
	edit(&next)
	p.savePull(x, &next)
}

func (p *prio) review(number uint64, author, verdict, body, commit string) {
	seq := must[uint64](p.t)(p.w.Next("review"))
	p.ok(p.w.Put(store.Reviews, store.Key{}.S("repo_1").U(number).U(seq), Review{ID: fmt.Sprintf("review-%d", seq),
		Seq: seq, Author: author, Verdict: verdict, Body: body, Commit: commit, SubmittedAt: ciT0,
		AcceptedRemovals: []string{}, Reactions: []Reaction{}}))
}

func (p *prio) register(r Registration, queueMax int) {
	_, err := Register(p.w, r, queueMax, ciT0)
	p.ok(err)
}

// enqueue registers branch's test of sha.
func (p *prio) enqueue(sha, branch string) { p.register(reg(sha, branch, "test"), 100) }

func (p *prio) attempts(sha string) []Attempt {
	return must[[]Attempt](p.t)(AttemptsOf(&p.w.Reader, "repo_1", sha))
}

func (p *prio) priority(a *Attempt) Priority { return must[Priority](p.t)(ClassOf(&p.w.Reader, a)) }

func (p *prio) take() *Claimed { return take(p.t, p.w) }

// takeSHAs claims one attempt per commit of shas, in that order.
func (p *prio) takeSHAs(shas ...string) {
	p.t.Helper()
	for _, sha := range shas {
		if got := p.take().Attempt.SHA; got != sha {
			p.t.Errorf("claimed %s, want %s", got, sha)
		}
	}
}

func (p *prio) finish(c *Claimed, conclusion string) *Attempt {
	return must[*Attempt](p.t)(finish(p.w, c, conclusion, ci.ResultInfo{}, ciT0))
}

func (p *prio) retry(id string) *Attempt { return must[*Attempt](p.t)(retry(p.w, id, 100, ciT0)) }

func TestProtectedRegistrationKeepsAQueuedPRRetryWithRunnerSelection(t *testing.T) {
	t.Parallel()
	prioTest(t, func(p *prio) {
		p.repo(1)
		p.pull(1, "feature", false)
		p.enqueue("head", "feature")
		old := p.finish(p.take(), "failure")
		selected := must[*Attempt](t)(RetrySelected(p.w, old.ID, 100, ciT0, "author",
			RunnerSelection{Runner: ptr("other"), ExcludeRunners: []string{}}))
		p.enqueue("head", "main")
		queued := p.attempts("head")
		if len(queued) != 2 || queued[1].ID != selected.ID || queued[1].Status != "queued" || !sameJSON(queued[1].RetryDecision, selected.RetryDecision) {
			t.Errorf("expected the selected retry to stay queued: %+v", queued)
		}
	})
}

func TestASuccessfulHeadLosesItsPendingCacheWhenThePullLeavesIt(t *testing.T) {
	t.Parallel()
	for _, closing := range []bool{false, true} {
		prioTest(t, func(p *prio) {
			p.repo(0)
			x := p.pull(1, "feature", false)
			reference := store.Key{}.S("repo_1").S("refs/heads/feature")
			p.ok(p.w.Put(store.Refs, reference, "first"))
			run := reg("first", "feature", "build")
			run.Pipeline.Jobs[0].Cache = &ci.CacheDef{Paths: []string{"target"}, KeyFiles: []string{}}
			p.register(run, 10)
			c := p.take()
			if !must[bool](t)(KeepsCache(&p.w.Reader, &c.Attempt)) {
				t.Error("a running head does not keep its cache")
			}
			_, err := finish(p.w, c, "success", ci.ResultInfo{ImageDigest: ptr(ciDigest), CacheKey: ptr(strings.Repeat("a", 64))}, ciT0)
			p.ok(err)
			decision := func() ci.CacheDecisionKind {
				return must[ci.CacheDecision](t)(CacheDecision(&p.w.Reader, "runner", c.Attempt.ID)).Kind
			}
			if got := decision(); got != ci.CacheKeep {
				t.Errorf("open head: %s", got)
			}
			if closing {
				p.changed(x, func(x *Pull) { x.State = "closed" })
			} else {
				p.ok(p.w.Put(store.Refs, reference, "second"))
			}
			if got := decision(); got != ci.CacheDiscard {
				t.Errorf("closing %v: %s", closing, got)
			}
		})
	}
}

func TestUnconsumedResultsAreLastWithSpecificReasons(t *testing.T) {
	t.Parallel()
	prioTest(t, func(p *prio) {
		wantReason := func(a *Attempt, want string) {
			t.Helper()
			if got := p.priority(a).Reason; got == nil || *got != want {
				t.Errorf("reason = %v, want %s", deref(got), want)
			}
		}
		p.enqueue("sha", "feature")
		a := p.attempts("sha")[0]
		wantReason(&a, "no repository record")
		orphan := a
		orphan.SHA = "absent"
		wantReason(&orphan, "no CI run")
		p.repo(1)
		x := p.pull(1, "feature", false)
		p.changed(x, func(x *Pull) { x.State, x.Merged = "closed", true })
		wantReason(&a, "no open pull request")
		_, err := BranchLeft(p.w, "repo_1", "sha", "feature", "next", ciT0)
		p.ok(err)
		retried := p.retry(a.ID)
		wantReason(retried, "no branch wants this commit")
		if got := p.take().Attempt.ID; got != retried.ID {
			t.Errorf("claimed %s, want the retry %s", got, retried.ID)
		}
	})
}

func TestAdmissionReservesCapacityForActiveClassesAndReportsWaitingDrafts(t *testing.T) {
	t.Parallel()
	prioTest(t, func(p *prio) {
		p.repo(1)
		p.pull(1, "draft", true)
		p.pull(2, "approved", false)
		p.review(2, "reviewer", "approve", "", "approved-sha")
		p.register(reg("draft-sha", "draft", "a", "b", "c", "d"), 4)
		p.register(reg("approved-sha", "approved", "one", "two"), 4)
		run := func(sha string) *Run { return must[*Run](t)(GetRun(&p.w.Reader, "repo_1", sha)) }
		if run("approved-sha").Waiting {
			t.Error("approved work waits")
		}
		p.register(reg("waiting", "draft", "test"), 4)
		waiting := run("waiting")
		if !waiting.Waiting {
			t.Error("a draft beyond the queue does not wait")
		}
		priority := must[Priority](t)(RunClass(&p.w.Reader, waiting))
		if got := priority.Details(ptr("Waiting for room"), true); deref(got) != "Waiting for room Deferred: draft pull request." {
			t.Errorf("details: %v", deref(got))
		}
		p.takeSHAs("approved-sha", "approved-sha")
	})
}

func TestWaitingAdmissionSortsAllRunsByClassThenSequence(t *testing.T) {
	t.Parallel()
	prioTest(t, func(p *prio) {
		p.repo(1)
		p.pull(1, "normal", false)
		p.pull(2, "approved", false)
		p.review(2, "reviewer", "approve", "", "approved-sha")
		p.register(reg("busy", "normal", "a", "b", "c", "d"), 4)
		for i := range 70 {
			p.register(reg(fmt.Sprintf("normal-%d", i), "normal", "test"), 4)
		}
		p.register(reg("approved-sha", "approved", "test"), 4)
		if !must[*Run](t)(GetRun(&p.w.Reader, "repo_1", "approved-sha")).Waiting {
			t.Error("approved-sha does not wait")
		}
		for _, sha := range []string{"approved-sha", "normal-0"} {
			p.take()
			admitted := must[[][2]string](t)(AdmitWaiting(p.w, 4, nil, ciT0))
			if !slices.Equal(admitted, [][2]string{{"acme/demo", sha}}) {
				t.Errorf("admitted %v, want %s", admitted, sha)
			}
		}
	})
}

func TestManualRetryUsesTheClassAfterReplacingOnlyItsOwnFailure(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		draft              bool
		failures           int
		approved, accepted bool
	}{
		{false, 1, false, true},
		{false, 1, true, true},
		{true, 1, false, false},
		{false, 2, false, false},
	} {
		prioTest(t, func(p *prio) {
			p.repo(1)
			p.pull(1, "feature", c.draft)
			p.required("sha", "test", "other")
			p.pull(2, "backlog", true)
			if c.approved {
				p.review(1, "reviewer", "approve", "", "sha")
			}
			p.register(reg("sha", "feature", "test", "other"), 4)
			var failed *Attempt
			for i := range 2 {
				conclusion := "success"
				if i < c.failures {
					conclusion = "failure"
				}
				if a := p.finish(p.take(), conclusion); i == 0 {
					failed = a
				}
			}
			p.register(reg("backlog-sha", "backlog", "a", "b", "c", "d"), 4)
			_, err := retry(p.w, failed.ID, 4, ciT0)
			if (err == nil) != c.accepted {
				t.Fatalf("%+v: %v", c, err)
			}
			if c.accepted {
				return
			}
			if e, _ := err.(*AppError); e == nil || e.Status != 503 || e.Code != "unavailable" {
				t.Errorf("%+v: %v", c, err)
			}
			current := must[[]Attempt](t)(CurrentAttempts(&p.w.Reader, "repo_1", "sha", []ci.JobDef{failed.Job}))
			if current[0].ID != failed.ID {
				t.Errorf("%+v: the failure was replaced by %s", c, current[0].ID)
			}
		})
	}
}
