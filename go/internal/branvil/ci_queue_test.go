package branvil

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/runner/ci"
)

// inTx runs f in a write transaction of s, failing the test on its error.
func inTx(t *testing.T, s *store.Store, f func(w *store.Writer) error) {
	t.Helper()
	if err := s.Write(f); err != nil {
		t.Fatal(err)
	}
}

// registerIn registers r with room for queueMax attempts at now.
func registerIn(t *testing.T, s *store.Store, r Registration, queueMax int, now string) bool {
	t.Helper()
	return must[bool](t)(write(s, func(w *store.Writer) (bool, error) { return Register(w, r, queueMax, now) }))
}

// claimIn claims for runner r at now, failing when nothing is queued.
func claimIn(t *testing.T, s *store.Store, now string) *Claimed {
	t.Helper()
	c := must[*Claimed](t)(write(s, func(w *store.Writer) (*Claimed, error) { return claim(w, "r", 60, now) }))
	if c == nil {
		t.Fatal("nothing to claim")
	}
	return c
}

// finishIn concludes c with conclusion and no result details at now.
func finishIn(t *testing.T, s *store.Store, c *Claimed, conclusion, now string) *Attempt {
	t.Helper()
	return must[*Attempt](t)(write(s, func(w *store.Writer) (*Attempt, error) {
		return finish(w, c, conclusion, ci.ResultInfo{}, now)
	}))
}

func attemptsIn(t *testing.T, s *store.Store, sha string) []Attempt {
	t.Helper()
	return must[[]Attempt](t)(read(s, func(r *store.Reader) ([]Attempt, error) { return AttemptsOf(r, "repo_1", sha) }))
}

func latestIn(t *testing.T, s *store.Store, sha string) []Attempt {
	t.Helper()
	return must[[]Attempt](t)(read(s, func(r *store.Reader) ([]Attempt, error) { return latestAttempts(r, "repo_1", sha) }))
}

func attemptIn(t *testing.T, s *store.Store, id string) *Attempt {
	t.Helper()
	return must[*Attempt](t)(read(s, func(r *store.Reader) (*Attempt, error) { return GetAttempt(r, id) }))
}

func runIn(t *testing.T, s *store.Store, sha string) *Run {
	t.Helper()
	return must[*Run](t)(read(s, func(r *store.Reader) (*Run, error) { return GetRun(r, "repo_1", sha) }))
}

// withJobs is feature's registration of sha with jobs.
func withJobs(sha string, jobs ...ci.JobDef) Registration {
	r := reg(sha, "feature")
	r.Pipeline = PipelineState{State: PipelineJobs, Jobs: jobs}
	return r
}

// changedJob is ciJob(name) with another command.
func changedJob(name string) ci.JobDef {
	j := ciJob(name)
	j.Commands = []string{"echo changed"}
	return j
}

func TestClaimsCarryTheRunsInputDigestOfTheirJob(t *testing.T) {
	t.Parallel()
	claimed := map[string]*string{}
	ciStore(t, func(w *store.Writer) error {
		r := reg("s1", "main", "test", "plain")
		r.Inputs = map[string]string{"test": "d1"}
		if _, err := Register(w, r, 10, ciT0); err != nil {
			return err
		}
		for {
			c, err := claim(w, "r", 60, ciT0)
			if err != nil || c == nil {
				return err
			}
			claimed[c.Attempt.Job.Name] = c.Attempt.Inputs
		}
	})
	if len(claimed) != 2 || claimed["plain"] != nil || claimed["test"] == nil || *claimed["test"] != "d1" {
		t.Errorf("claimed inputs %v", claimed)
	}
}

func TestManualRetriesAndTheirInterruptionRequeuesAlwaysExecute(t *testing.T) {
	t.Parallel()
	s := openStore(t)
	source := execute(t, s, "s1", ciT0)
	inTx(t, s, func(w *store.Writer) error {
		again, err := retry(w, source.ID, 10, ciT1)
		if err != nil {
			return err
		}
		if again.AllowReuse {
			t.Error("a manual retry allows reuse")
		}
		c, err := claim(w, "r", 60, ciT1)
		if err != nil {
			return err
		}
		if c.Reuse != nil {
			t.Error("a manual retry is offered a reuse")
		}
		info := ci.ResultInfo{ImageDigest: ptr(ciDigest), ReusedFrom: &source.ID}
		if _, err := finish(w, c, "success", info, ciT1); err == nil {
			t.Error("a manual retry finished as a reuse")
		}
		if _, err := Expire(w, ciT2); err != nil {
			return err
		}
		next, err := claim(w, "r", 60, ciT2)
		if err != nil {
			return err
		}
		if next.Attempt.AllowReuse || next.Reuse != nil {
			t.Errorf("the requeued retry may reuse: %+v", next)
		}
		return nil
	})
}

func TestARetrySurvivesDepartureOnlyWhenItIsQueuedAfterTheDeparture(t *testing.T) {
	t.Parallel()
	for _, branch := range []string{"gate/3", "feature"} {
		for _, departureFirst := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s departure first %v", branch, departureFirst), func(t *testing.T) {
				ciStore(t, func(w *store.Writer) error {
					if _, err := Register(w, reg("s1", branch, "test"), 10, ciT0); err != nil {
						return err
					}
					original := take(t, w)
					if _, err := finish(w, original, "failure", ci.ResultInfo{}, ciT0); err != nil {
						return err
					}
					leave := func() error {
						_, err := BranchLeft(w, "repo_1", "s1", branch, "deleted", ciT1)
						return err
					}
					if departureFirst {
						if err := leave(); err != nil {
							return err
						}
					}
					again, err := retry(w, original.Attempt.ID, 10, ciT1)
					if err != nil {
						return err
					}
					if again.Number != 2 {
						t.Errorf("retry number %d", again.Number)
					}
					if !departureFirst {
						if err := leave(); err != nil {
							return err
						}
					}
					run := must[*Run](t)(GetRun(&w.Reader, "repo_1", "s1"))
					if len(run.Branches) != 0 || run.SupersededBy == nil || *run.SupersededBy != "deleted" {
						t.Errorf("run %+v", run)
					}
					a := must[*Attempt](t)(GetAttempt(&w.Reader, again.ID))
					pending := must[int](t)(pendingCount(&w.Reader, 10))
					next, err := claim(w, "runner", 60, ciT1)
					if err != nil {
						return err
					}
					if departureFirst {
						if a.Status != "queued" || a.Superseded || pending != 1 || next == nil || next.Attempt.ID != again.ID {
							t.Errorf("retry after departure: %+v, %d pending, claimed %+v", a, pending, next)
						}
					} else if a.Status != "completed" || *a.Conclusion != "cancelled" || !a.Superseded ||
						!strings.HasPrefix(*a.Details, "Superseded:") || pending != 0 || next != nil {
						t.Errorf("retry before departure: %+v, %d pending, claimed %+v", a, pending, next)
					}
					return nil
				})
			})
		}
	}
}

func TestAFastForwardLandsTheCachedHeadWithoutQueuingAnotherAttempt(t *testing.T) {
	t.Parallel()
	s := openStore(t)
	pr := reg("s1", "feature", "build", "lint")
	pr.Pipeline.Jobs[0].Cache = &ci.CacheDef{Paths: []string{"target"}, KeyFiles: []string{}}
	pipeline := pr.Pipeline
	registerIn(t, s, pr, 10, ciT0)
	for range 2 {
		c := claimIn(t, s, ciT0)
		if c.Attempt.CacheScope != "branch:feature" {
			t.Errorf("scope %s", c.Attempt.CacheScope)
		}
		info := ci.ResultInfo{ImageDigest: ptr(ciDigest)}
		if c.Attempt.Job.Cache != nil {
			info.CacheKey = ptr(ciCacheKey)
		}
		must[*Attempt](t)(write(s, func(w *store.Writer) (*Attempt, error) { return finish(w, c, "success", info, ciT1) }))
	}
	merged := func() Registration {
		r := reg("s1", "main")
		r.Pipeline = pipeline
		return r
	}
	if !registerIn(t, s, merged(), 10, ciT2) {
		t.Error("landing changed nothing")
	}
	attempts := attemptsIn(t, s, "s1")
	if len(attempts) != 2 {
		t.Fatalf("attempts %+v", attempts)
	}
	build := attempts[slices.IndexFunc(attempts, func(a Attempt) bool { return a.Job.Name == "build" })]
	decision := func(runner string) ci.CacheDecisionKind {
		return must[ci.CacheDecision](t)(read(s, func(r *store.Reader) (ci.CacheDecision, error) {
			return CacheDecision(r, runner, build.ID)
		})).Kind
	}
	if decision("r") != ci.CachePublish || decision("other") != ci.CacheDiscard {
		t.Errorf("cache decisions %s, %s", decision("r"), decision("other"))
	}
	nothing := func(now string) {
		t.Helper()
		if c := must[*Claimed](t)(write(s, func(w *store.Writer) (*Claimed, error) { return claim(w, "r", 60, now) })); c != nil {
			t.Errorf("claimed %+v", c.Attempt)
		}
	}
	nothing(ciT2)
	// Registered again (the reconciler), nothing more runs.
	registerIn(t, s, merged(), 10, ciT3)
	nothing(ciT3)
}

func TestAnAttemptTakesTheScopeItsRunHasWhenClaimed(t *testing.T) {
	t.Parallel()
	s := openStore(t)
	registerIn(t, s, reg("s1", "feature", "test"), 10, ciT0)
	// Merged before a runner claimed it: main now wants the commit.
	registerIn(t, s, reg("s1", "main", "test"), 10, ciT0)
	if c := claimIn(t, s, ciT0); c.Attempt.CacheScope != "protected" {
		t.Errorf("merged scope %s", c.Attempt.CacheScope)
	}
	registerIn(t, s, reg("s2", "feature", "test"), 10, ciT0)
	if c := claimIn(t, s, ciT0); c.Attempt.CacheScope != "branch:feature" {
		t.Errorf("branch scope %s", c.Attempt.CacheScope)
	}
}

func TestSweepUsesTheEarliestLeaseOrRunnerAbsenceDeadline(t *testing.T) {
	t.Parallel()
	s := ciStore(t, func(w *store.Writer) error {
		if _, err := Register(w, reg("s1", "feature", "test", "lint"), 10, ciT0); err != nil {
			return err
		}
		_, err := claim(w, "runner", 60, ciT0)
		return err
	})
	deadline := func(sweptAt string, absent uint64) string {
		t.Helper()
		at := must[*string](t)(read(s, func(r *store.Reader) (*string, error) { return NextSweepAt(r, sweptAt, absent) }))
		if at == nil {
			return ""
		}
		return *at
	}
	if got := deadline(ciT0, 30); got != ciT1 {
		t.Errorf("absence first: %s", got)
	}
	if got := deadline(ciT0, 90); got != Later(ciT0, 60) {
		t.Errorf("lease first: %s", got)
	}
	// An old queued job that survived a sweep is checked again at the
	// normal interval, without keeping an elapsed deadline armed.
	if got := deadline(ciT2, 30); got != Later(ciT0, 60) {
		t.Errorf("after a sweep: %s", got)
	}
	inTx(t, s, func(w *store.Writer) error { _, err := Expire(w, ciT2); return err })
	if got := deadline(ciT2, 30); got != Later(ciT2, 30) {
		t.Errorf("after the expiry: %s", got)
	}
}

func TestAnInterruptedJobIsQueuedAgainAheadOfWhatWasQueuedAfterIt(t *testing.T) {
	t.Parallel()
	s := openStore(t)
	registerIn(t, s, reg("s1", "feature", "test"), 10, ciT0)
	c1 := claimIn(t, s, ciT0)
	registerIn(t, s, reg("s2", "other", "test"), 10, ciT0)
	inTx(t, s, func(w *store.Writer) error { _, err := Expire(w, ciT2); return err })
	again := claimIn(t, s, ciT2)
	if again.Attempt.SHA != "s1" || again.Attempt.Number != 2 {
		t.Errorf("claimed %s #%d", again.Attempt.SHA, again.Attempt.Number)
	}
	// Stopped by the service, it keeps its place too. Only the given
	// runner's.
	interrupt := func(runner, why string) [][2]string {
		return must[[][2]string](t)(write(s, func(w *store.Writer) ([][2]string, error) {
			return InterruptRunning(w, &runner, why, ciT2)
		}))
	}
	if changed := interrupt("other", "-"); len(changed) != 0 {
		t.Errorf("another runner's: %v", changed)
	}
	interrupt("R", "GuildBotics stopped")
	if old := attemptIn(t, s, again.Attempt.ID); !strings.Contains(*old.Details, "GuildBotics stopped. Retry the job.") {
		t.Errorf("details %q", *old.Details)
	}
	if c := claimIn(t, s, ciT2); c.Attempt.SHA != "s2" {
		t.Errorf("claimed %s", c.Attempt.SHA)
	}
	if first := attemptIn(t, s, c1.Attempt.ID); !strings.Contains(*first.Details, "queued again in its place") {
		t.Errorf("details %q", *first.Details)
	}
	noIndexProblems(t, s)
}

func TestACommitStillWantedByAnotherBranchIsNotSuperseded(t *testing.T) {
	t.Parallel()
	s := openStore(t)
	registerIn(t, s, reg("s1", "a", "test"), 10, ciT0)
	registerIn(t, s, reg("s1", "b", "test"), 10, ciT0)
	inTx(t, s, func(w *store.Writer) error { _, err := BranchLeft(w, "repo_1", "s1", "a", "s2", ciT1); return err })
	latest := latestIn(t, s, "s1")
	if len(latest) != 1 || latest[0].Status != "queued" {
		t.Errorf("one queued attempt for both branches: %+v", latest)
	}
}

func TestAdmissionUsesNamedOrderThenPipelineAndNeverReordersExistingAttempts(t *testing.T) {
	t.Parallel()
	bySeq := func(w *store.Writer) []Attempt {
		attempts := must[[]Attempt](t)(AttemptsOf(&w.Reader, "repo_1", "sha"))
		slices.SortFunc(attempts, func(a, b Attempt) int { return compareUint(a.Seq, b.Seq) })
		return attempts
	}
	ciStore(t, func(w *store.Writer) error {
		r := reg("sha", "feature", "a", "b", "c", "d")
		r.Order = []string{"removed", "c", "a"}
		if _, err := Register(w, r, 10, ciT0); err != nil {
			return err
		}
		before := bySeq(w)
		var names []string
		for _, a := range before {
			names = append(names, a.Job.Name)
		}
		if !slices.Equal(names, []string{"c", "a", "b", "d"}) {
			t.Errorf("admission order %v", names)
		}
		if _, err := Register(w, reg("sha", "feature", "a", "b", "c", "d"), 10, ciT1); err != nil {
			return err
		}
		if after := bySeq(w); !sameJSON(after, before) {
			t.Errorf("reordered: %+v", after)
		}
		return nil
	})
}

func TestAFullQueueMakesRunsWaitAndAdmitsThemInOrder(t *testing.T) {
	t.Parallel()
	s := openStore(t)
	registerIn(t, s, reg("s1", "a", "x", "y"), 2, ciT0)
	registerIn(t, s, reg("s2", "b", "x"), 2, ciT0)
	if !runIn(t, s, "s2").Waiting || len(latestIn(t, s, "s2")) != 0 {
		t.Fatal("s2 is not waiting")
	}
	id := latestIn(t, s, "s1")[0].ID
	inTx(t, s, func(w *store.Writer) error { _, err := Cancel(w, id, "ken", ciT0); return err })
	// One slot free: s2 fits now.
	admitted := must[[][2]string](t)(write(s, func(w *store.Writer) ([][2]string, error) {
		return AdmitWaiting(w, 2, nil, ciT1)
	}))
	if len(admitted) != 1 || latestIn(t, s, "s2")[0].Status != "queued" {
		t.Errorf("admitted %v", admitted)
	}
	// The queue is full again: a retry is refused explicitly.
	_, err := write(s, func(w *store.Writer) (*Attempt, error) { return retry(w, id, 2, ciT1) })
	if errCode(err) != "unavailable" {
		t.Errorf("retry into a full queue: %v", err)
	}
	noIndexProblems(t, s)
}

func TestATakenPipelineStopsTheOldDefinitionAndRetriesTheCurrentOne(t *testing.T) {
	t.Parallel()
	s := openStore(t)
	changed := changedJob("test")
	// The old definition of test runs when the run takes the new one: it is
	// asked to stop, and the new definition is queued.
	registerIn(t, s, reg("s1", "feature", "test"), 10, ciT0)
	old := claimIn(t, s, ciT0)
	registerIn(t, s, withJobs("s1", changed), 10, ciT0)
	if !attemptIn(t, s, old.Attempt.ID).CancelRequested {
		t.Error("the old definition was not asked to stop")
	}
	// Its lease runs out: it is not queued again.
	inTx(t, s, func(w *store.Writer) error { _, err := Expire(w, ciT2); return err })
	var shape []string
	for _, a := range attemptsIn(t, s, "s1") {
		shape = append(shape, fmt.Sprintf("%d %v %s", a.Number, sameJob(&a.Job, &changed), a.Status))
	}
	if !slices.Equal(shape, []string{"1 false completed", "2 true queued"}) {
		t.Errorf("attempts %v", shape)
	}
	// The current attempt fails and is retried; the old one is history.
	c := claimIn(t, s, ciT2)
	if c.Attempt.Number != 2 {
		t.Errorf("claimed #%d", c.Attempt.Number)
	}
	finishIn(t, s, c, "failure", ciT2)
	again := must[*Attempt](t)(write(s, func(w *store.Writer) (*Attempt, error) { return retry(w, c.Attempt.ID, 10, ciT2) }))
	if again.Number != 3 || !sameJob(&again.Job, &changed) {
		t.Errorf("retry %+v", again)
	}
	_, err := write(s, func(w *store.Writer) (*Attempt, error) { return retry(w, old.Attempt.ID, 10, ciT2) })
	if errCode(err) != "conflict" {
		t.Errorf("retry of the old definition: %v", err)
	}
	// Leaving the commit ends every unfinished attempt.
	inTx(t, s, func(w *store.Writer) error {
		_, err := BranchLeft(w, "repo_1", "s1", "feature", "s2", ciT2)
		return err
	})
	for _, a := range attemptsIn(t, s, "s1") {
		if a.Status != "completed" {
			t.Errorf("unfinished %+v", a)
		}
	}
}

func TestTakingTheSamePipelineStopsOnlyUnfinishedAttemptsOfAnotherDefinition(t *testing.T) {
	t.Parallel()
	s := openStore(t)
	// As an upgrade can leave it: an old definition still running beside
	// the run's pipeline.
	registerIn(t, s, reg("s1", "feature", "test"), 10, ciT0)
	old := claimIn(t, s, ciT0)
	pipeline := PipelineState{State: PipelineJobs, Jobs: []ci.JobDef{changedJob("test")}}
	stopped := must[int](t)(write(s, func(w *store.Writer) (int, error) {
		run := must[*Run](t)(GetRun(&w.Reader, "repo_1", "s1"))
		run.Pipeline = pipeline
		if err := PutRun(w, run); err != nil {
			return 0, err
		}
		// The run already has this pipeline; the old attempt stops.
		return TakePipeline(w, run, pipeline, "stop", ciT0)
	}))
	if stopped != 1 || !attemptIn(t, s, old.Attempt.ID).CancelRequested {
		t.Errorf("stopped %d", stopped)
	}
	inTx(t, s, func(w *store.Writer) error { _, err := Expire(w, ciT2); return err })
	if n := len(attemptsIn(t, s, "s1")); n != 1 {
		t.Errorf("%d attempts", n)
	}
}

func TestAnAttemptOfAnotherDefinitionIsNotRetried(t *testing.T) {
	t.Parallel()
	s := openStore(t)
	changed := changedJob("test")
	registerIn(t, s, reg("s1", "feature", "test"), 10, ciT0)
	c := claimIn(t, s, ciT0)
	finishIn(t, s, c, "success", ciT0)
	// The run takes another definition (as the upgrade does for a run no
	// branch wants now): the old attempt is the newest, and only history.
	inTx(t, s, func(w *store.Writer) error {
		run := must[*Run](t)(GetRun(&w.Reader, "repo_1", "s1"))
		if _, err := TakePipeline(w, run, PipelineState{State: PipelineJobs, Jobs: []ci.JobDef{changed}}, "stop", ciT0); err != nil {
			return err
		}
		return PutRun(w, run)
	})
	_, err := write(s, func(w *store.Writer) (*Attempt, error) { return retry(w, c.Attempt.ID, 10, ciT1) })
	if errCode(err) != "conflict" {
		t.Errorf("retry of history: %v", err)
	}
	// A registration queues the current definition, and says so.
	if !registerIn(t, s, withJobs("s1", changed), 10, ciT1) {
		t.Error("the registration says nothing changed")
	}
	current := must[[]Attempt](t)(read(s, func(r *store.Reader) ([]Attempt, error) {
		return CurrentAttempts(r, "repo_1", "s1", []ci.JobDef{changed})
	}))
	if current[0].Number != 2 || current[0].Status != "queued" {
		t.Errorf("current %+v", current[0])
	}
}

func TestAnAdmittedRunRunsOnlyJobsWithoutACurrentAttempt(t *testing.T) {
	t.Parallel()
	s := openStore(t)
	registerIn(t, s, reg("s1", "feature", "a", "b"), 10, ciT0)
	for range 2 {
		finishIn(t, s, claimIn(t, s, ciT0), "success", ciT0)
	}
	// The queue is full when the run takes a pipeline with a new b.
	registerIn(t, s, reg("s2", "other", "x"), 1, ciT0)
	registerIn(t, s, withJobs("s1", ciJob("a"), changedJob("b")), 1, ciT0)
	if !runIn(t, s, "s1").Waiting {
		t.Fatal("s1 is not waiting")
	}
	x := attemptsIn(t, s, "s2")[0].ID
	inTx(t, s, func(w *store.Writer) error { _, err := Cancel(w, x, "ken", ciT1); return err })
	admitted := must[[][2]string](t)(write(s, func(w *store.Writer) ([][2]string, error) {
		return AdmitWaiting(w, 1, nil, ciT1)
	}))
	if len(admitted) != 1 {
		t.Errorf("admitted %v", admitted)
	}
	var shape []string
	for _, a := range attemptsIn(t, s, "s1") {
		shape = append(shape, fmt.Sprint(a.Job.Name, a.Number, a.Status))
	}
	if !slices.Equal(shape, []string{"a1completed", "b1completed", "b2queued"}) {
		t.Errorf("attempts %v", shape)
	}
}

func TestQueuedAttemptsFailToStartWithoutARunner(t *testing.T) {
	t.Parallel()
	s := openStore(t)
	registerIn(t, s, reg("s1", "a", "x"), 10, ciT0)
	failed := func(before string) [][2]string {
		return must[[][2]string](t)(write(s, func(w *store.Writer) ([][2]string, error) {
			return failQueued(w, before, "no runner", ciT1)
		}))
	}
	if changed := failed(ciT0); len(changed) != 0 {
		t.Errorf("failed too early: %v", changed)
	}
	if changed := failed(ciT1); len(changed) != 1 {
		t.Errorf("failed %v", changed)
	}
	l := latestIn(t, s, "s1")
	if *l[0].Conclusion != "startup_failure" || *l[0].Details != "Diagnostics: “no runner” Retry the job." {
		t.Errorf("latest %+v", l[0])
	}
	// Retry makes attempt 2.
	a2 := must[*Attempt](t)(write(s, func(w *store.Writer) (*Attempt, error) { return retry(w, l[0].ID, 10, ciT1) }))
	if a2.Number != 2 || latestIn(t, s, "s1")[0].ID != a2.ID {
		t.Errorf("retry %+v", a2)
	}
}
