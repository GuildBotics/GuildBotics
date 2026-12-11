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

// class is the class of sha's first attempt.
func (p *prio) class(sha string) Class { return p.priority(&p.attempts(sha)[0]).Class }

func (p *prio) wantClass(sha string, want Class) {
	p.t.Helper()
	if got := p.class(sha); got != want {
		p.t.Errorf("class of %s = %d, want %d", sha, got, want)
	}
}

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

func (p *prio) details(a *Attempt) *string { return must[*string](p.t)(AttemptDetails(&p.w.Reader, a)) }

func (p *prio) wantDetails(a *Attempt, want *string) {
	p.t.Helper()
	if got := p.details(a); !sameJSON(got, want) {
		p.t.Errorf("details = %v, want %v", deref(got), deref(want))
	}
}

func TestProtectedRegistrationReplacesAQueuedPRRetryWithRunnerSelection(t *testing.T) {
	t.Parallel()
	prioTest(t, func(p *prio) {
		p.repo(1)
		p.pull(1, "feature", false)
		p.enqueue("head", "feature")
		old := p.finish(p.take(), "failure")
		selected := must[*Attempt](t)(RetrySelected(p.w, old.ID, 100, ciT0, "author",
			RunnerSelection{Runner: ptr("other"), ExcludeRunners: []string{}}))
		p.enqueue("head", "main")
		cancelled := must[*Attempt](t)(GetAttempt(&p.w.Reader, selected.ID))
		if *cancelled.Conclusion != "cancelled" || !sameJSON(cancelled.RetryDecision, selected.RetryDecision) {
			t.Errorf("the selected retry: %+v", cancelled)
		}
		protected := p.take().Attempt
		if protected.CacheScope != "protected" || protected.RetryDecision != nil {
			t.Errorf("the protected attempt: %+v", protected)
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

func TestReviewsDraftsAndAnswersAreRecomputedAtClaimTime(t *testing.T) {
	t.Parallel()
	prioTest(t, func(p *prio) {
		p.repo(1)
		p.pull(1, "older", false)
		p.enqueue("older", "older")
		x := p.pull(2, "newer", false)
		p.enqueue("newer", "newer")
		for _, step := range []struct {
			author, verdict, body string
			want                  Class
		}{
			{"reviewer", "request_changes", "", ClassNormal},
			{"reviewer", "request_changes", "Fix this", ClassDeferred},
			{"author", "comment", "Answered", ClassNormal},
		} {
			p.review(2, step.author, step.verdict, step.body, "newer")
			p.wantClass("newer", step.want)
		}
		p.review(2, "reviewer", "approve", "", "newer")
		if first := must[[]QueuedJob](t)(ScheduledJobs(&p.w.Reader, false))[0]; first.Attempt.SHA != "newer" {
			t.Errorf("scheduled first: %s", first.Attempt.SHA)
		}
		p.takeSHAs("newer")
		draft := *x
		draft.Draft = true
		p.savePull(x, &draft)
		p.wantClass("newer", ClassLast)
		p.savePull(&draft, x)
		p.wantClass("newer", ClassLanding)
		p.enqueue("pushed", "newer")
		p.wantClass("pushed", ClassNormal)
		// Sufficient approvals dominate a different reviewer's objection.
		p.repo(2)
		p.review(2, "one", "approve", "", "pushed")
		p.review(2, "two", "approve", "", "pushed")
		p.review(2, "three", "request_changes", "Fix", "pushed")
		p.wantClass("pushed", ClassLanding)
	})
}

func TestRequiredFailuresMissingJobsAndManualRetryShareCheckRules(t *testing.T) {
	t.Parallel()
	const failedDetails = "Deferred: required check test failed on this commit. " +
		"It runs when no protected-branch, near-landing or normal job is queued."
	prioTest(t, func(p *prio) {
		p.repo(1)
		p.pull(1, "feature", false)
		p.required("sha", "test")
		p.register(reg("sha", "feature", "test", "optional"), 100)
		c := p.take()
		if c.Attempt.Job.Name != "test" {
			t.Fatalf("claimed %s", c.Attempt.Job.Name)
		}
		failed := p.finish(c, "failure")
		p.wantClass("sha", ClassDeferred)
		queued := p.attempts("sha")[slices.IndexFunc(p.attempts("sha"), func(a Attempt) bool { return a.Job.Name == "optional" })]
		if queued.Status != "queued" {
			t.Errorf("optional is %s", queued.Status)
		}
		p.wantDetails(&queued, ptr(failedDetails))
		p.wantDetails(failed, failed.DisplayDetails())
		p.retry(failed.ID)
		p.wantDetails(&queued, queued.DisplayDetails())
		p.wantClass("sha", ClassNormal)
		optional := p.take()
		if optional.Attempt.Job.Name != "optional" {
			t.Fatalf("claimed %s", optional.Attempt.Job.Name)
		}
		p.finish(optional, "failure")
		p.wantClass("sha", ClassNormal)
		p.review(1, "reviewer", "approve", "", "sha")
		p.wantClass("sha", ClassLanding)
		p.required("sha", "missing")
		p.wantClass("sha", ClassDeferred)
	})
}

func TestGateLeavingClosedPullsAndMultipleBranchesChooseTheBestClass(t *testing.T) {
	t.Parallel()
	prioTest(t, func(p *prio) {
		p.repo(1)
		x := p.pull(1, "feature", true)
		p.enqueue("sha", "feature")
		p.pull(2, "feature", false)
		p.review(2, "reviewer", "approve", "", "sha")
		p.wantClass("sha", ClassLanding)
		p.changed(x, func(x *Pull) { x.State = "closed" })
		p.enqueue("closed", "unused")
		p.wantClass("closed", ClassLast)
		p.enqueue("normal", "normal")
		p.pull(3, "normal", false)
		p.enqueue("gate", "gate/2")
		p.wantClass("gate", ClassLast)
		p.enqueue("sha", "release")
		p.wantClass("sha", ClassProtected)
		p.takeSHAs("sha", "normal")
	})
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

func TestProtectedAutomaticRetriesOvertakeOlderPullWorkWithoutReuse(t *testing.T) {
	t.Parallel()
	prioTest(t, func(p *prio) {
		p.repo(1)
		p.pull(1, "feature", false)
		p.enqueue("older", "feature")
		p.enqueue("main", "main")
		c := p.take()
		if c.Attempt.SHA != "main" {
			t.Fatalf("claimed %s", c.Attempt.SHA)
		}
		p.finish(c, "failure")
		automatic := p.take()
		if a := automatic.Attempt; a.SHA != "main" || a.AutoRetry == nil || a.AllowReuse || automatic.Reuse != nil {
			t.Errorf("the automatic retry: %+v", automatic)
		}
		p.takeSHAs("older")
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

func TestDeferredDetailsFollowCurrentRecordsAndPreserveRetryExplanations(t *testing.T) {
	t.Parallel()
	const (
		noRepository = "Deferred: no repository record. It runs when no other job is queued."
		normalSuffix = " It runs when no protected-branch, near-landing or normal job is queued."
		requested    = "Deferred: changes requested by reviewer (approvals 0/1)." + normalSuffix
		automatic    = "Automatic retry 1/3 of root. runner interruption Deferred:"
		missing      = "Deferred: required check missing failed on this commit." + normalSuffix
	)
	prioTest(t, func(p *prio) {
		contains := func(a *Attempt, part string, prefix bool) {
			t.Helper()
			text := deref(p.details(a))
			if prefix && !strings.HasPrefix(text, part) || !prefix && !strings.Contains(text, part) {
				t.Errorf("details %q lack %q", text, part)
			}
		}
		p.enqueue("sha", "feature")
		a := p.attempts("sha")[0]
		p.wantDetails(&a, ptr(noRepository))
		p.repo(1)
		x := p.pull(1, "feature", false)
		p.wantDetails(&a, a.DisplayDetails())
		p.review(1, "reviewer", "request_changes", "Please fix", "sha")
		contains(&a, requested, false)
		a.AutoRetry = &AutoRetry{RootAttempt: "root", Number: 1}
		a.Details = ptr("runner interruption")
		contains(&a, automatic, true)
		a.AutoRetry, a.Details = nil, nil
		p.required("sha", "missing")
		p.wantDetails(&a, ptr(missing))
		a.Status = "in_progress"
		p.wantDetails(&a, a.DisplayDetails())
		a.Status = "queued"
		p.changed(x, func(x *Pull) { x.State = "closed" })
		contains(&a, "Deferred: no open pull request.", false)
		_, err := BranchLeft(p.w, "repo_1", "sha", "feature", "next", ciT0)
		p.ok(err)
		contains(p.retry(a.ID), "Deferred: no branch wants this commit.", false)
	})
}
