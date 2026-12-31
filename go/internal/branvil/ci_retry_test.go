package branvil

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/runner/ci"
)

// retryLatest is the current attempt of the first job of repo_1's commit sha.
func retryLatest(t *testing.T, r *store.Reader, sha string) Attempt {
	t.Helper()
	latest := must[[]Attempt](t)(latestAttempts(r, "repo_1", sha))
	if len(latest) == 0 {
		t.Fatalf("no attempt of %s", sha)
	}
	return latest[0]
}

// retryLatestJob is the current attempt of job of repo_1's commit sha.
func retryLatestJob(t *testing.T, s *store.Store, sha, job string) Attempt {
	t.Helper()
	latest := must[[]Attempt](t)(read(s, func(r *store.Reader) ([]Attempt, error) { return latestAttempts(r, "repo_1", sha) }))
	i := slices.IndexFunc(latest, func(a Attempt) bool { return a.Job.Name == job })
	if i < 0 {
		t.Fatalf("no attempt of %s", job)
	}
	return latest[i]
}

func retryClaim(t *testing.T, w *store.Writer, runner string, leaseSecs uint64, now string) *Claimed {
	t.Helper()
	c := must[*Claimed](t)(claim(w, runner, leaseSecs, now))
	if c == nil {
		t.Fatal("nothing to claim")
	}
	return c
}

func TestAutomaticRetriesAreAtomicBoundedAndExecuteEvenWithAFullQueue(t *testing.T) {
	t.Parallel()
	var current *Claimed
	s := ciStore(t, func(w *store.Writer) error {
		requireTest(t, w)
		must[bool](t)(Register(w, reg("sha", "main", "test"), 1, ciT0))
		current = retryClaim(t, w, "r", 60, ciT0)
		_, err := Register(w, reg("other", "feature", "other"), 1, ciT0)
		return err
	})
	rootID, rootSeq := current.Attempt.ID, current.Attempt.Seq
	for n := uint64(1); n <= 4; n++ {
		err := s.Write(func(w *store.Writer) error {
			conclusion := "failure"
			if n%2 == 0 {
				conclusion = "timed_out"
			}
			done := must[*Attempt](t)(Finish(w, current.Attempt.ID, current.Lease, conclusion, ptr("exit 1"), ci.ResultInfo{}, ciT0))
			latest := retryLatest(t, &w.Reader, "sha")
			if n > MaxAutoRetries {
				if done.ID != latest.ID {
					t.Errorf("the exhausted failure is current: %s, %s", done.ID, latest.ID)
				}
				return nil
			}
			if latest.Status != "queued" {
				t.Fatalf("failure must never be the current check: %s", latest.Status)
			}
			if *latest.AutoRetry != (AutoRetry{RootAttempt: rootID, Number: n}) || latest.AllowReuse || latest.Seq != rootSeq {
				t.Errorf("retry %d: %+v", n, latest)
			}
			current = retryClaim(t, w, "r", 60, ciT0)
			if current.Attempt.ID != latest.ID || current.Reuse != nil {
				t.Errorf("claimed %+v", current)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if all := must[[]Attempt](t)(read(s, func(r *store.Reader) ([]Attempt, error) { return AttemptsOf(r, "repo_1", "sha") })); len(all) != 4 {
		t.Errorf("%d attempts", len(all))
	}
}

func TestAutomaticRetryTargetsAllProtectedChecksAndOnlyRetryableEndings(t *testing.T) {
	t.Parallel()
	for _, c := range []string{"pr", "optional", "startup", "cancelled", "skipped", "success", "cancel_request", "superseded", "definition"} {
		ciStore(t, func(w *store.Writer) error {
			requireTest(t, w)
			branch, name := "main", "test"
			if c == "pr" {
				branch = "feature"
			}
			if c == "optional" {
				name = "optional"
			}
			must[bool](t)(Register(w, reg("sha", branch, name), 10, ciT0))
			claim := retryClaim(t, w, "r", 60, ciT0)
			switch c {
			case "cancel_request":
				must[*Attempt](t)(Cancel(w, claim.Attempt.ID, "owner", ciT0))
			case "superseded":
				must[bool](t)(BranchLeft(w, "repo_1", "sha", branch, "new", ciT0))
			case "definition":
				must[bool](t)(Register(w, reg("sha", branch, "other"), 10, ciT0))
			}
			conclusion := map[string]string{"startup": "startup_failure", "cancelled": "cancelled", "skipped": "skipped",
				"success": "success"}[c]
			if conclusion == "" {
				conclusion = "failure"
			}
			must[*Attempt](t)(finish(w, claim, conclusion, ci.ResultInfo{}, ciT0))
			retries := 0
			for _, a := range must[[]Attempt](t)(AttemptsOf(&w.Reader, "repo_1", "sha")) {
				if a.AutoRetry != nil {
					retries++
				}
			}
			if want := map[bool]int{true: 1}[c == "optional" || c == "startup"]; retries != want {
				t.Errorf("%s: %d automatic retries", c, retries)
			}
			return nil
		})
	}
}

func TestRecoveryGuidanceFollowsQueuedRetriesAndReturnsToManualAfterTheBudget(t *testing.T) {
	t.Parallel()
	for _, cause := range []string{"lease", "stop", "no_runner"} {
		ciStore(t, func(w *store.Writer) error {
			requireTest(t, w)
			must[bool](t)(Register(w, reg("sha", "main", "test"), 10, ciT0))
			for number := uint64(1); number <= 4; number++ {
				start := Later(ciT0, number*300)
				firstEnd, secondEnd := Later(start, 61), Later(start, 122)
				end := func(now string) {
					if cause == "lease" {
						must[[][2]string](t)(Expire(w, now))
					} else {
						must[[][2]string](t)(InterruptRunning(w, nil, "service stopped", now))
					}
				}
				var ended *Attempt
				if cause == "no_runner" {
					// A retry waiting for a runner cannot fail for absence
					// again until it was claimed and requeued by an interruption.
					if retryLatest(t, &w.Reader, "sha").WaitForRunner {
						retryClaim(t, w, "runner", 60, start)
						must[[][2]string](t)(InterruptRunning(w, nil, "service stopped", start))
					}
					id := retryLatest(t, &w.Reader, "sha").ID
					must[[][2]string](t)(failQueued(w, firstEnd, "Start the runner", firstEnd))
					ended = must[*Attempt](t)(GetAttempt(&w.Reader, id))
				} else {
					retryClaim(t, w, "runner", 60, start)
					end(firstEnd)
					second := retryClaim(t, w, "runner", 60, firstEnd)
					end(secondEnd)
					ended = must[*Attempt](t)(GetAttempt(&w.Reader, second.Attempt.ID))
				}
				details := *ended.Details
				current := retryLatest(t, &w.Reader, "sha")
				if number <= MaxAutoRetries {
					if current.Status != "queued" || !strings.Contains(details, fmt.Sprintf("Automatic retry %d/3 queued as %s", number, current.ID)) ||
						strings.Contains(details, "Retry the job") {
						t.Errorf("%s %d: %s %s", cause, number, current.Status, details)
					}
					if _, err := retry(w, ended.ID, 10, secondEnd); err == nil {
						t.Errorf("%s %d: a replaced attempt was retried", cause, number)
					}
					continue
				}
				if current.ID != ended.ID || !strings.Contains(details, "Retry the job") || strings.Contains(details, "queued as") {
					t.Errorf("%s: %s", cause, details)
				}
				manual := must[*Attempt](t)(retry(w, ended.ID, 10, secondEnd))
				if manual.AutoRetry != nil || retryClaim(t, w, "runner", 60, secondEnd).Attempt.ID != manual.ID {
					t.Errorf("%s: manual retry %+v", cause, manual)
				}
			}
			return nil
		})
	}
}

func TestDisabledRunnerRecoveryPreservesTheProtectedRetryBudget(t *testing.T) {
	t.Parallel()
	disabled := func(*Attempt) (*Unavailable, error) { return &Unavailable{Disabled: []string{"worker"}}, nil }
	ciStore(t, func(w *store.Writer) error {
		requireTest(t, w)
		must[bool](t)(Register(w, reg("sha", "main", "test"), 10, ciT0))
		for number := uint64(0); number <= MaxAutoRetries; number++ {
			now := Later(ciT0, 100*(number+1))
			before := retryLatest(t, &w.Reader, "sha")
			must[[][2]string](t)(FailUnavailableAttempts(w, ciT0, disabled))
			must[[][2]string](t)(FailUnavailableAttempts(w, ciT0, disabled))
			failed := must[*Attempt](t)(GetAttempt(&w.Reader, before.ID))
			if *failed.Conclusion != "startup_failure" || !slices.Equal(failed.CIDisabledRunners, []string{"worker"}) {
				t.Errorf("failed %+v", failed)
			}
			waiting := retryLatest(t, &w.Reader, "sha")
			if len(failed.Notices) != 1 || failed.Notices[0].Params["attempt"] != waiting.ID || !strings.Contains(*failed.Details, "queued") {
				t.Errorf("recovery %v: %s", failed.Notices, *failed.Details)
			}
			if waiting.Number != before.Number+1 || !waiting.WaitForRunner || !sameJSON(waiting.AutoRetry, before.AutoRetry) {
				t.Errorf("waiting %+v", waiting)
			}
			c := retryClaim(t, w, "worker", 60, now)
			got := uint64(0)
			if c.Attempt.AutoRetry != nil {
				got = c.Attempt.AutoRetry.Number
			}
			if c.Attempt.ID != waiting.ID || c.Attempt.WaitForRunner || got != number {
				t.Errorf("claimed %+v", c.Attempt)
			}
			must[*Attempt](t)(finish(w, c, "startup_failure", ci.ResultInfo{}, now))
		}
		exhausted := retryLatest(t, &w.Reader, "sha")
		if exhausted.Status != "completed" || exhausted.AutoRetry.Number != MaxAutoRetries {
			t.Errorf("exhausted %+v", exhausted)
		}
		return nil
	})
}

func TestAbsentRunnerRetryWaitsThenInterruptionsPreserveItsBudget(t *testing.T) {
	t.Parallel()
	ciStore(t, func(w *store.Writer) error {
		requireTest(t, w)
		must[bool](t)(Register(w, reg("sha", "main", "test"), 10, ciT0))
		must[[][2]string](t)(failQueued(w, ciT1, "No runner", ciT1))
		root := must[[]Attempt](t)(AttemptsOf(&w.Reader, "repo_1", "sha"))[0]
		for range 5 {
			must[[][2]string](t)(failQueued(w, ciT3, "Still no runner", ciT3))
		}
		waiting := retryLatest(t, &w.Reader, "sha")
		if !waiting.WaitForRunner || waiting.AutoRetry.Number != 1 {
			t.Errorf("waiting %+v", waiting)
		}
		if n := len(must[[]Attempt](t)(AttemptsOf(&w.Reader, "repo_1", "sha"))); n != 2 {
			t.Errorf("%d attempts", n)
		}
		c := retryClaim(t, w, "returned", 60, ciT3)
		if c.Attempt.WaitForRunner || c.Reuse != nil {
			t.Errorf("claimed %+v", c)
		}
		must[[][2]string](t)(InterruptRunning(w, nil, "stopped", ciT3))
		requeued := retryClaim(t, w, "returned", 60, ciT3).Attempt
		if *requeued.AutoRetry != *waiting.AutoRetry || !requeued.AfterInterrupt || requeued.AllowReuse {
			t.Errorf("requeued %+v", requeued)
		}
		must[[][2]string](t)(InterruptRunning(w, nil, "stopped again", ciT3))
		next := retryLatest(t, &w.Reader, "sha")
		if next.Status != "queued" || next.AfterInterrupt || *next.AutoRetry != (AutoRetry{RootAttempt: root.ID, Number: 2}) {
			t.Errorf("next %+v", next)
		}
		return nil
	})
}

func TestSecondInterruptionStartsARetryAndManualRetryStartsANewBudget(t *testing.T) {
	t.Parallel()
	ciStore(t, func(w *store.Writer) error {
		requireTest(t, w)
		must[bool](t)(Register(w, reg("sha", "main", "test"), 10, ciT0))
		retryClaim(t, w, "r", 1, ciT0)
		must[[][2]string](t)(Expire(w, ciT1))
		interrupted := retryClaim(t, w, "r", 1, ciT1)
		must[[][2]string](t)(Expire(w, ciT2))
		auto := retryClaim(t, w, "r", 60, ciT2)
		if *auto.Attempt.AutoRetry != (AutoRetry{RootAttempt: interrupted.Attempt.ID, Number: 1}) {
			t.Errorf("automatic retry %+v", auto.Attempt.AutoRetry)
		}
		success := must[*Attempt](t)(finish(w, auto, "success", ci.ResultInfo{}, ciT2))
		manual := must[*Attempt](t)(retry(w, success.ID, 10, ciT2))
		if manual.AutoRetry != nil {
			t.Errorf("manual %+v", manual.AutoRetry)
		}
		must[*Attempt](t)(finish(w, retryClaim(t, w, "r", 60, ciT2), "failure", ci.ResultInfo{}, ciT2))
		if next := retryLatest(t, &w.Reader, "sha"); *next.AutoRetry != (AutoRetry{RootAttempt: manual.ID, Number: 1}) {
			t.Errorf("new budget %+v", next.AutoRetry)
		}
		return nil
	})
}

func TestYieldedReplacementsKeepQueuePositionAndFinishOrExpireWithoutRequeue(t *testing.T) {
	t.Parallel()
	for _, expire := range []bool{false, true} {
		ciStore(t, func(w *store.Writer) error {
			must[bool](t)(Register(w, reg("sha", "feature", "test", "wait"), 2, ciT0))
			old := retryClaim(t, w, "runner", 60, ciT0)
			latest := must[[]Attempt](t)(latestAttempts(&w.Reader, "repo_1", "sha"))
			queued := latest[slices.IndexFunc(latest, func(a Attempt) bool { return a.Status == "queued" })]
			yielded := must[[]Attempt](t)(YieldChecks(w, "repo_1", "sha", "author", ciT0))
			if len(yielded) != 1 {
				t.Fatalf("yielded %d", len(yielded))
			}
			next, was := yielded[0], old.Attempt
			if next.Seq != was.Seq || next.Number != was.Number+1 || next.AfterInterrupt || next.Network != was.Network ||
				next.CacheScope != was.CacheScope || !sameJSON(next.CacheKey, was.CacheKey) || next.AllowReuse != was.AllowReuse {
				t.Errorf("replacement %+v", next)
			}
			if must[*Attempt](t)(GetAttempt(&w.Reader, queued.ID)).Seq != queued.Seq {
				t.Error("the queued attempt moved")
			}
			if again := must[[]Attempt](t)(YieldChecks(w, "repo_1", "sha", "author", ciT0)); len(again) != 0 {
				t.Errorf("yielded again %d", len(again))
			}
			if expire {
				must[[][2]string](t)(Expire(w, ciT2))
			} else {
				must[*Attempt](t)(finish(w, old, "failure", ci.ResultInfo{}, ciT1))
			}
			if a := must[*Attempt](t)(GetAttempt(&w.Reader, was.ID)); *a.Conclusion != "cancelled" {
				t.Errorf("old ended %s", *a.Conclusion)
			}
			if n := len(must[[]Attempt](t)(AttemptsOf(&w.Reader, "repo_1", "sha"))); n != 3 {
				t.Errorf("%d attempts", n)
			}
			latest = must[[]Attempt](t)(latestAttempts(&w.Reader, "repo_1", "sha"))
			if i := slices.IndexFunc(latest, func(a Attempt) bool { return a.Job.Name == next.Job.Name }); latest[i].ID != next.ID {
				t.Errorf("current %s", latest[i].ID)
			}
			if c := retryClaim(t, w, "runner", 60, ciT2); c.Attempt.ID != next.ID {
				t.Errorf("claimed %s", c.Attempt.ID)
			}
			return nil
		})
	}
}

// selected is feature's registration of sha with jobs web and rust (paths
// web/** and rust/**), selected against pull 1's base, skipping skipped.
func selected(sha string, skipped ...string) Registration {
	r := reg(sha, "feature", "web", "rust")
	for i := range r.Pipeline.Jobs {
		r.Pipeline.Jobs[i].Paths = []string{r.Pipeline.Jobs[i].Name + "/**"}
	}
	r.Selection = &JobSelection{PostMergeJobs: []string{}, SkippedJobs: append([]string{}, skipped...),
		Bases: []SelectionBase{{Pull: 1, Base: "main", BaseSHA: "base", MergeBase: ptr("merge-base")}}}
	return r
}

func retryRegister(t *testing.T, s *store.Store, r Registration, queueMax int, now string) bool {
	t.Helper()
	return must[bool](t)(write(s, func(w *store.Writer) (bool, error) { return Register(w, r, queueMax, now) }))
}

func TestPostMergeReselectionPreservesRunningAndManualWorkAndReplacesQueued(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"queued", "running", "manual"} {
		s := openStore(t)
		retryRegister(t, s, selected("s1"), 10, ciT0)
		web := retryLatestJob(t, s, "s1", "web")
		must[*Claimed](t)(write(s, func(w *store.Writer) (*Claimed, error) {
			switch mode {
			case "running":
				return claim(w, "runner", 60, ciT0)
			case "manual":
				must[*Attempt](t)(Cancel(w, web.ID, "member1", ciT0))
				_, err := retry(w, web.ID, 10, ciT0)
				return nil, err
			}
			return nil, nil
		}))
		postMerge := selected("s1", "web")
		postMerge.Selection.PostMergeJobs = []string{"web"}
		retryRegister(t, s, postMerge, 10, ciT1)
		a := retryLatestJob(t, s, "s1", "web")
		switch mode {
		case "queued":
			if *a.Conclusion != "skipped" || a.PathSkip.Reason != SkipPostMerge {
				t.Errorf("queued: %+v", a)
			}
			history := must[[]Attempt](t)(read(s, func(r *store.Reader) ([]Attempt, error) { return AttemptsOf(r, "repo_1", "s1") }))
			if slices.ContainsFunc(history, func(a Attempt) bool { return a.concluded("cancelled") }) {
				t.Error("a decision cancelled an attempt")
			}
			retryRegister(t, s, selected("s1"), 10, ciT2)
			if a := retryLatestJob(t, s, "s1", "web"); a.Status != "queued" || a.PathSkip != nil {
				t.Errorf("reselected: %+v", a)
			}
		default:
			want := map[string]string{"running": "in_progress", "manual": "queued"}[mode]
			if a.PathSkip != nil || a.CancelRequested || a.Status != want {
				t.Errorf("%s: %+v", mode, a)
			}
		}
		noIndexProblems(t, s)
	}
}

func TestPathSelectionIsIdempotentUsesOnlyRealSlotsAndSurvivesWaiting(t *testing.T) {
	t.Parallel()
	s := openStore(t)
	retryRegister(t, s, reg("busy", "other", "busy"), 1, ciT0)
	retryRegister(t, s, selected("s1", "rust"), 1, ciT0)
	before := must[[]Attempt](t)(read(s, func(r *store.Reader) ([]Attempt, error) { return latestAttempts(r, "repo_1", "s1") }))
	if len(before) != 1 || *before[0].Conclusion != "skipped" || before[0].PathSkip == nil {
		t.Fatalf("before %+v", before)
	}
	if run := must[*Run](t)(read(s, func(r *store.Reader) (*Run, error) { return GetRun(r, "repo_1", "s1") })); !run.Waiting {
		t.Error("the run does not wait")
	}
	if retryRegister(t, s, selected("s1", "rust"), 1, ciT1) {
		t.Error("the same selection changed something")
	}
	after := must[[]Attempt](t)(read(s, func(r *store.Reader) ([]Attempt, error) { return latestAttempts(r, "repo_1", "s1") }))
	if !sameJSON(after, before) {
		t.Errorf("after %+v", after)
	}
	takeAt := func(now string) *Claimed {
		return must[*Claimed](t)(write(s, func(w *store.Writer) (*Claimed, error) { return claim(w, "runner", 60, now) }))
	}
	must[[][2]string](t)(write(s, func(w *store.Writer) ([][2]string, error) {
		busy := retryLatest(t, &w.Reader, "busy")
		if _, err := Cancel(w, busy.ID, "member1", ciT1); err != nil {
			return nil, err
		}
		return AdmitWaiting(w, 1, nil, ciT1)
	}))
	if c := takeAt(ciT1); c == nil || c.Attempt.Job.Name != "web" {
		t.Fatalf("claimed %+v", c)
	}
	if c := takeAt(ciT1); c != nil {
		t.Errorf("claimed a skipped job %+v", c.Attempt)
	}
	retryRegister(t, s, selected("s1"), 1, ciT2)
	c := takeAt(ciT2)
	if c == nil || c.Attempt.Job.Name != "rust" || c.Attempt.PathSkip != nil || c.Attempt.Number != 2 {
		t.Fatalf("claimed %+v", c)
	}
	noIndexProblems(t, s)
}

func TestFirstVerificationRecordsTheEffectiveSelectionBeforeReplacingIt(t *testing.T) {
	t.Parallel()
	s := ciStore(t, func(w *store.Writer) error {
		must[bool](t)(Register(w, reg("busy", "other", "busy"), 1, ciT0))
		must[bool](t)(Register(w, selected("s1", "rust"), 1, ciT0))
		// Reselection invalidates the skip, but the queue cannot admit its replacement yet.
		must[bool](t)(Register(w, selected("s1"), 1, ciT1))
		protected := selected("s1")
		protected.Branch, protected.Protected = "main", true
		_, err := Register(w, protected, 1, ciT2)
		return err
	})
	run := must[*Run](t)(read(s, func(r *store.Reader) (*Run, error) { return GetRun(r, "repo_1", "s1") }))
	before := *run.BeforeVerification
	i := slices.IndexFunc(before, func(p PriorCheck) bool { return p.Result.Name == "rust" })
	if rust := before[i].Result; rust.Status != "queued" || rust.AttemptID != nil || rust.Conclusion != nil {
		t.Errorf("rust %+v", rust)
	}
}
