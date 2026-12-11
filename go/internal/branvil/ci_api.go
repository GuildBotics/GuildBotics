package branvil

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/cifile"
	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/loopbackauth"
	"guildbotics/go/internal/runner"
	"guildbotics/go/internal/runner/ci"
)

// The CI's member and runner API (Rust ci/api.rs): attempts, logs,
// retry/cancel and artifacts for members (`/repos/{repo}/jobs/...`), and the
// runner API (`/runner/...`, runner-kind members only).

// logChunkMax is one log append request at most.
const logChunkMax = 1 << 20

// maxArtifactsPerAttempt is how many artifacts one attempt keeps.
const maxArtifactsPerAttempt = 16

// AttemptView is an attempt as a member sees it.
type AttemptView struct {
	PathSkip        *PathSkip                   `json:"path_skip"`
	ID              string                      `json:"id"`
	RetrySupported  bool                        `json:"retry_supported"`
	RetryRunners    []string                    `json:"retry_runners"`
	RetryDecision   *RetryDecision              `json:"retry_decision"`
	RetryWait       *RetryWait                  `json:"retry_wait"`
	RunnerDeferrals SortedMap[ResourceDeferral] `json:"runner_deferrals"`
	RunnerRecovery  *RunnerRecovery             `json:"runner_recovery"`
	URL             string                      `json:"url"`
	Repository      string                      `json:"repository"`
	Job             string                      `json:"job"`
	Attempt         uint64                      `json:"attempt"`
	Runner          *string                     `json:"runner"`
	SHA             string                      `json:"sha"`
	ImageDigest     *string                     `json:"image_digest"`
	Allocation      *Allocation                 `json:"allocation"`
	RunnerClaim     *RunnerClaim                `json:"runner_claim"`
	PeakMemoryMiB   *uint64                     `json:"peak_memory_mib"`
	Resources       *ci.AttemptResources        `json:"resources"`
	ReusedFrom      *ReusedFrom                 `json:"reused_from"`
	Status          string                      `json:"status"`
	Conclusion      *string                     `json:"conclusion"`
	Details         *string                     `json:"details"`
	// CIDisabledRunners is left out when empty.
	CIDisabledRunners []string `json:"ci_disabled_runners,omitempty"`
	CancelRequested   bool     `json:"cancel_requested"`
	CreatedAt         string   `json:"created_at"`
	StartedAt         *string  `json:"started_at"`
	FinishedAt        *string  `json:"finished_at"`
	ArtifactNames     []string `json:"artifact_names"`
	LogBytes          uint64   `json:"log_bytes"`
}

// attemptView is x as a member sees it.
func (a *App) attemptView(x *Attempt) (*AttemptView, error) {
	type state struct {
		source   Source
		details  *string
		runners  []string
		recovery *RunnerRecovery
	}
	s, err := read(a.Store, func(r *store.Reader) (*state, error) {
		s := &state{runners: []string{}}
		run, err := GetRun(r, x.Repo, x.SHA)
		if err != nil {
			return nil, err
		}
		if run != nil && x.Status == "completed" && x.Purpose == PurposeCheck {
			supported, err := RunnerSelectionSupported(r, run)
			if err != nil {
				return nil, err
			}
			if supported {
				if s.runners, err = a.matchingRunners(r, x.Job.Image); err != nil {
					return nil, err
				}
			}
		}
		if x.Number > 1 && x.concluded("success") {
			history, err := AttemptsOf(r, x.Repo, x.SHA)
			if err != nil {
				return nil, err
			}
			s.recovery = x.RunnerRecovery(history)
		}
		if s.source, err = sourceOf(r, x); err != nil {
			return nil, err
		}
		s.details, err = AttemptDetails(r, x)
		return s, err
	})
	if err != nil {
		return nil, err
	}
	names := []string{}
	if !s.source.Attempt.ArtifactsPruned {
		for _, m := range s.source.Attempt.Artifacts {
			names = append(names, m.Name)
		}
	}
	return &AttemptView{PathSkip: x.PathSkip, ID: x.ID, RetrySupported: x.Purpose == PurposeCheck, RetryRunners: s.runners,
		RetryDecision: x.RetryDecision, RetryWait: a.retryWait(x), RunnerDeferrals: x.RunnerDeferrals,
		RunnerRecovery: s.recovery, URL: a.jobURL(x.RepoPath, x.ID), Repository: x.RepoPath, Job: x.Job.Name,
		Attempt: x.Number, Runner: x.Runner, SHA: x.SHA, ImageDigest: x.ImageDigest, Allocation: x.Allocation,
		RunnerClaim: x.RunnerClaim, PeakMemoryMiB: x.PeakMemoryMiB, Resources: x.Resources,
		ReusedFrom: a.reusedFrom(x, &s.source), Status: x.Status, Conclusion: x.Conclusion, Details: s.details,
		CIDisabledRunners: x.CIDisabledRunners, CancelRequested: x.CancelRequested, CreatedAt: x.CreatedAt,
		StartedAt: x.StartedAt, FinishedAt: x.FinishedAt, ArtifactNames: names, LogBytes: a.LogSize(x.ID)}, nil
}

// ---------------------------------------------------------------- member endpoints

// attemptOf is the attempt id of repository repoPath as the caller may see
// it.
func (a *App) attemptOf(c *caller, repoPath, id string) (*Repo, *Attempt, error) {
	repo, err := a.visible(c, repoPath)
	if err != nil {
		return nil, nil, err
	}
	notFound := errNotFound("No CI attempt %s in %s.", id, repo.Path)
	if !ci.ValidAttemptID(id) {
		return nil, nil, notFound
	}
	x, err := read(a.Store, func(r *store.Reader) (*Attempt, error) { return GetAttempt(r, id) })
	if err != nil {
		return nil, nil, err
	}
	if x == nil || x.Repo != repo.ID {
		return nil, nil, notFound
	}
	return repo, x, nil
}

// AttemptSummary is one attempt of a commit's job, as the list of that
// job's attempts shows it.
type AttemptSummary struct {
	ID         string  `json:"id"`
	Job        string  `json:"job"`
	SHA        string  `json:"sha"`
	Attempt    uint64  `json:"attempt"`
	Runner     *string `json:"runner"`
	Status     string  `json:"status"`
	Conclusion *string `json:"conclusion"`
	// CreatedAt is when the attempt was queued: it waited for a runner until
	// StartedAt.
	CreatedAt  string  `json:"created_at"`
	StartedAt  *string `json:"started_at"`
	FinishedAt *string `json:"finished_at"`
	URL        string  `json:"url"`
}

func (a *App) attemptSummary(repoPath string, x *Attempt) AttemptSummary {
	return AttemptSummary{ID: x.ID, Job: x.Job.Name, SHA: x.SHA, Attempt: x.Number, Runner: x.Runner, Status: x.Status,
		Conclusion: x.Conclusion, CreatedAt: x.CreatedAt, StartedAt: x.StartedAt, FinishedAt: x.FinishedAt,
		URL: a.jobURL(repoPath, x.ID)}
}

// PullAttempts is every check attempt of every commit of pull request
// number, in the order they were queued: each head pushed to it, with their
// retries, also heads it has replaced since (Run.Pulls).
func (a *App) PullAttempts(ctx context.Context, c *caller, repoPath string, number uint64) ([]AttemptSummary, error) {
	repo, p, err := a.visiblePull(c, repoPath, number)
	if err != nil {
		return nil, err
	}
	// A closed pull request that did not merge reads its commits from where
	// its branch is now, which may be another pull request's work since.
	shas := map[string]bool{}
	if p.State == "open" || p.Merged {
		tips, err := a.tips(ctx, repo)
		if err != nil {
			return nil, err
		}
		if base, head := baseOf(p, tips), headOf(p, tips); base != "" && head != "" {
			commits, err := a.git.commits(ctx, a.Layout.RepoDir(repo.Path), base+".."+head)
			if err != nil {
				return nil, err
			}
			for _, commit := range commits {
				shas[commit.SHA] = true
			}
		}
	}
	attempts, err := read(a.Store, func(r *store.Reader) ([]Attempt, error) {
		asked, err := PullSHAs(r, repo.ID, number)
		if err != nil {
			return nil, err
		}
		for _, sha := range asked {
			shas[sha] = true
		}
		var out []Attempt
		for _, sha := range slices.Sorted(maps.Keys(shas)) {
			of, err := AttemptsOf(r, repo.ID, sha)
			if err != nil {
				return nil, err
			}
			out = append(out, of...)
		}
		return out, nil
	})
	if err != nil {
		return nil, err
	}
	attempts = slices.DeleteFunc(attempts, func(x Attempt) bool { return x.Purpose != PurposeCheck })
	slices.SortStableFunc(attempts, func(x, y Attempt) int {
		if c := strings.Compare(x.CreatedAt, y.CreatedAt); c != 0 {
			return c
		}
		return compareUint(x.Seq, y.Seq)
	})
	out := []AttemptSummary{}
	for i := range attempts {
		out = append(out, a.attemptSummary(repo.Path, &attempts[i]))
	}
	return out, nil
}

// JobAttempts is every attempt of the same commit and job as attempt id, by
// number.
func (a *App) JobAttempts(c *caller, repoPath, id string) ([]AttemptSummary, error) {
	repo, x, err := a.attemptOf(c, repoPath, id)
	if err != nil {
		return nil, err
	}
	attempts, err := read(a.Store, func(r *store.Reader) ([]Attempt, error) { return AttemptsOf(r, x.Repo, x.SHA) })
	if err != nil {
		return nil, err
	}
	out := []AttemptSummary{}
	for i := range attempts {
		if attempts[i].Job.Name == x.Job.Name {
			out = append(out, a.attemptSummary(repo.Path, &attempts[i]))
		}
	}
	return out, nil
}

// TestFailureView is a failing attempt of a test with its page.
type TestFailureView struct {
	Failure TestFailure `json:",embed"`
	URL     string      `json:"url"`
}

// TestFailures are the failing attempts of test name in repoPath, newest
// first; none for a name no report can hold.
func (a *App) TestFailures(c *caller, repoPath, name string) ([]TestFailureView, error) {
	repo, err := a.visible(c, repoPath)
	if err != nil {
		return nil, err
	}
	out := []TestFailureView{}
	if !cifile.ValidTestName(name) {
		return out, nil
	}
	failures, err := read(a.Store, func(r *store.Reader) ([]TestFailure, error) { return testHistory(r, repo.ID, name) })
	for _, f := range failures {
		out = append(out, TestFailureView{f, a.jobURL(repo.Path, f.AttemptID)})
	}
	return out, err
}

// JobLogView is the tail of an attempt's log.
type JobLogView struct {
	Log       string `json:"log"`
	LogBytes  uint64 `json:"log_bytes"`
	Truncated bool   `json:"truncated"`
	Pruned    bool   `json:"pruned"`
}

// JobLog is the last tail bytes (1 B to 4 MiB) of attempt id's log, or of
// the log of the upstream host's check run id.
func (a *App) JobLog(ctx context.Context, c *caller, repoPath, id string, tail uint64) (*JobLogView, error) {
	tail = min(max(tail, 1), 4<<20)
	repo, err := a.visible(c, repoPath)
	if err != nil {
		return nil, err
	}
	if v, err := a.upstreamCheckLog(ctx, repo, id, int(tail)); v != nil || err != nil {
		return v, err
	}
	_, x, err := a.attemptOf(c, repoPath, id)
	if err != nil {
		return nil, err
	}
	log, size, err := a.LogTail(x.ID, tail)
	if err != nil {
		return nil, err
	}
	return &JobLogView{Log: log, LogBytes: size, Truncated: size > tail, Pruned: x.LogsPruned}, nil
}

// RetryJob queues attempt id again, on the runners selection allows. Ref
// cleanup may still be cancelling work after its landing state became
// visible: the retry takes the repository lock to follow that cleanup.
func (a *App) RetryJob(ctx context.Context, c *caller, repoPath, id string, selection RunnerSelection) (*AttemptView, error) {
	repo, x, err := a.attemptOf(c, repoPath, id)
	if err != nil {
		return nil, err
	}
	who := c.name()
	var retried *Attempt
	err = a.Locked(ctx, repo.ID, func(context.Context) error {
		queueMax, at := int(a.ci.config.QueueMax), now()
		retried, err = write(a.Store, func(w *store.Writer) (*Attempt, error) {
			if _, err := writableByID(&w.Reader, x.Repo); err != nil {
				return nil, err
			}
			if !selection.IsEmpty() {
				if err := a.canonicalSelection(&w.Reader, x, &selection); err != nil {
					return nil, err
				}
			}
			return RetrySelected(w, x.ID, queueMax, at, who, selection)
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	a.Events.Publish("verification", repo.Path, "")
	a.Events.Publish("check", repo.Path, retried.SHA)
	return a.attemptView(retried)
}

// canonicalSelection names selection's runners as their members are named:
// each must be a runner with x's image and the Hub's version.
func (a *App) canonicalSelection(r *store.Reader, x *Attempt, selection *RunnerSelection) error {
	names, err := a.matchingRunners(r, x.Job.Image)
	if err != nil {
		return err
	}
	canonical := func(name string) (string, error) {
		if i := slices.IndexFunc(names, func(n string) bool { return fold(n) == fold(name) }); i >= 0 {
			return names[i], nil
		}
		return "", newError(http.StatusBadRequest, "retry_runner_ineligible", "Select a runner with the job's image and the Hub version.")
	}
	if selection.Runner != nil {
		name, err := canonical(*selection.Runner)
		if err != nil {
			return err
		}
		selection.Runner = &name
	}
	excluded := make([]string, 0, len(selection.ExcludeRunners))
	for _, n := range selection.ExcludeRunners {
		name, err := canonical(n)
		if err != nil {
			return err
		}
		excluded = append(excluded, name)
	}
	slices.Sort(excluded)
	selection.ExcludeRunners = slices.Compact(excluded)
	if selection.Runner != nil && slices.Contains(selection.ExcludeRunners, *selection.Runner) {
		return newError(http.StatusBadRequest, "retry_runner_excluded", "The selected runner is also excluded.")
	}
	return nil
}

// YieldChecksView is the head whose checks were yielded and the attempts
// that yielded.
type YieldChecksView struct {
	Head    string        `json:"head"`
	Yielded []AttemptView `json:"yielded"`
}

// YieldPullChecks lets the author of pull request number give its head's
// queued checks' places to other work.
func (a *App) YieldPullChecks(ctx context.Context, c *caller, repoPath string, number uint64) (*YieldChecksView, error) {
	repo, _, err := a.visiblePull(c, repoPath, number)
	if err != nil {
		return nil, err
	}
	who := c.name()
	var head string
	var attempts []Attempt
	err = a.Locked(ctx, repo.ID, func(ctx context.Context) error {
		p, err := read(a.Store, func(r *store.Reader) (*Pull, error) { return loadPull(r, repo, number) })
		if err != nil {
			return err
		}
		if fold(who) != fold(p.Author) {
			return errForbidden("Only the pull request author may yield checks.")
		}
		tips, err := a.tips(ctx, repo)
		if err != nil {
			return err
		}
		head = headOf(p, tips)
		if p.State != "open" {
			return nil
		}
		attempts, err = write(a.Store, func(w *store.Writer) ([]Attempt, error) {
			return YieldChecks(w, repo.ID, head, who, now())
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	if len(attempts) > 0 {
		a.Events.Publish("check", repo.Path, head)
	}
	view := &YieldChecksView{Head: head, Yielded: []AttemptView{}}
	for i := range attempts {
		v, err := a.attemptView(&attempts[i])
		if err != nil {
			return nil, err
		}
		view.Yielded = append(view.Yielded, *v)
	}
	return view, nil
}

// CancelJob asks attempt id to stop.
func (a *App) CancelJob(c *caller, repoPath, id string) (*AttemptView, error) {
	repo, x, err := a.attemptOf(c, repoPath, id)
	if err != nil {
		return nil, err
	}
	who, at := c.name(), now()
	cancelled, err := write(a.Store, func(w *store.Writer) (*Attempt, error) { return Cancel(w, x.ID, who, at) })
	if err != nil {
		return nil, err
	}
	a.Events.Publish("check", repo.Path, cancelled.SHA)
	return a.attemptView(cancelled)
}

// ArtifactFile opens the artifact name of commit sha: the newest attempt's
// that has it.
func (a *App) ArtifactFile(c *caller, repoPath, sha, name string) (*os.File, error) {
	repo, err := a.visible(c, repoPath)
	if err != nil {
		return nil, err
	}
	notFound := errNotFound("No artifact %s of %s in %s.", name, sha, repo.Path)
	if !isSHA(sha) || !validName(name) {
		return nil, notFound
	}
	x, err := read(a.Store, func(r *store.Reader) (*Attempt, error) {
		return artifactAttempt(r, repo.ID, strings.ToLower(sha), name)
	})
	if err != nil {
		return nil, err
	}
	if x == nil {
		return nil, notFound
	}
	file, err := os.Open(a.ArtifactPath(x.ID, name))
	if err != nil {
		return nil, notFound
	}
	return file, nil
}

func (a *App) artifactGet(r *request, w http.ResponseWriter) {
	name := r.path("name")
	file, err := a.ArtifactFile(r.caller, r.path("repo"), r.path("sha"), name)
	if err != nil {
		writeError(w, err)
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		writeError(w, errInternal(err))
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s.zip\"", name))
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, file)
}

// ---------------------------------------------------------------- runner API

// runnerBody is the request's JSON body, read only once the caller is a
// runner: a member of another kind is refused before its body is looked at.
func runnerBody[T any](r *request) (T, error) {
	if err := requireRunner(r.caller); err != nil {
		var zero T
		return zero, err
	}
	return decode[T](r)
}

func requireRunner(c *caller) error {
	if c.member.Kind != MemberRunner {
		return errForbidden("The runner API needs a token of a runner member (`guildbotics runner register`).")
	}
	return nil
}

func leaseOf(r *request) (string, error) {
	lease := r.Header.Get(ci.LeaseHeader)
	if lease == "" {
		return "", errInvalid("The X-Branvil-Lease header is required.")
	}
	return lease, nil
}

func noLease(id string) error { return errConflict("No current lease for attempt %s.", id) }

// leased is attempt id when lease is its current lease.
func (a *App) leased(id, lease string) (*Attempt, error) {
	if !ci.ValidAttemptID(id) {
		return nil, noLease(id)
	}
	at := now()
	return read(a.Store, func(r *store.Reader) (*Attempt, error) { return Leased(r, id, lease, at) })
}

func (a *App) runnerHealth(c *caller) (*ci.RunnerHealth, error) {
	if err := requireRunner(c); err != nil {
		return nil, err
	}
	limits, _ := a.ci.settings.RunnerLimits(c.name())
	return &ci.RunnerHealth{Version: base.BuildVersion(), MaxJobs: &limits.MaxJobs, CacheMaxMiB: &limits.CacheMaxMiB}, nil
}

func (a *App) runnerCache(c *caller, ids []string) (SortedMap[ci.CacheDecision], error) {
	if err := requireRunner(c); err != nil {
		return nil, err
	}
	if len(ids) > ci.CacheDecisionBatch || slices.ContainsFunc(ids, func(id string) bool { return !ci.ValidAttemptID(id) }) {
		return nil, errInvalid("Expected a bounded list of CI attempt IDs.")
	}
	runner := c.name()
	return read(a.Store, func(r *store.Reader) (SortedMap[ci.CacheDecision], error) {
		out := SortedMap[ci.CacheDecision]{}
		for _, id := range ids {
			d, err := CacheDecision(r, runner, id)
			if err != nil {
				return nil, err
			}
			out[id] = d
		}
		return out, nil
	})
}

// ClaimView is a claimed attempt as its runner gets it.
type ClaimView struct {
	Execution   ci.ExecutionLimits `json:",embed"`
	AttemptID   string             `json:"attempt_id"`
	Lease       string             `json:"lease"`
	ExpiresAt   string             `json:"expires_at"`
	LeaseSecs   uint64             `json:"lease_secs"`
	ReuseOnly   bool               `json:"reuse_only"`
	Repo        string             `json:"repo"`
	SHA         string             `json:"sha"`
	Attempt     uint64             `json:"attempt"`
	Job         ci.JobDef          `json:"job"`
	VerifiedSHA *string            `json:"verified_sha"`
	CacheWrite  bool               `json:"cache_write"`
	Network     bool               `json:"network"`
	// QueuedSecs is how long the attempt waited in the queue.
	QueuedSecs uint64    `json:"queued_secs"`
	Reuse      *ci.Reuse `json:"reuse"`
	// MemberKeep is the member runs' checkouts to keep (#649).
	MemberKeep *[]string `json:"member_keep,omitzero"`
}

// memberUsage is what the member runs on runner hold of its slots (#649:
// the host's member_usage, Rust api.rs:685-686). Until then none runs.
func (a *App) memberUsage(string) ci.Usage { return ci.Usage{} }

// memberRunWork is the member-run part of a claim (#649: the host's
// member_subject_closed, member_run_capacity_locked, place_hub_member_run
// and member_runs_for_runner, Rust api.rs:690-736), given whether runner
// accepts work. Until then no member work is waiting: nil. A Member work
// answers the claim; an Idle one gives the checkouts to keep.
func (a *App) memberRunWork(string, *ci.RunnerReport, bool) *ci.ClaimedWork { return nil }

// Claim reports the runner c and gives it the next job it can run: nil when
// there is none (204).
func (a *App) Claim(ctx context.Context, c *caller, report ci.RunnerReport) (any, error) {
	if err := requireRunner(c); err != nil {
		return nil, err
	}
	report.Images = slices.DeleteFunc(report.Images, func(i ci.Image) bool { return i.Architecture != report.Architecture })
	if m := report.Machine; m != nil && (m.LogicalCPUs == 0 || m.TotalMemoryMiB == 0 || m.AvailableMemoryMiB > m.TotalMemoryMiB) {
		report.Machine = nil
	}
	a.ci.admission.Lock()
	defer a.ci.admission.Unlock()
	runner := c.name()
	limits, _ := a.ci.settings.RunnerLimits(runner)
	memberUsage := a.memberUsage(runner)
	accept := acceptsWork(&report, limits, memberUsage)
	reportedAt := a.ReportRunner(runner, c.member.DisplayName, report)
	work := a.memberRunWork(runner, &report, accept)
	var memberKeep *[]string
	if work != nil {
		if work.Work == ci.WorkMember {
			return work, nil
		}
		memberKeep = &work.Keep
	}
	idle := func() any {
		if work == nil {
			return nil
		}
		return work
	}
	if !accept || !a.ci.settings.CIEnabled(runner) {
		return idle(), nil
	}
	claimRunner, err := a.claimRunner(runner, &report, limits, reportedAt, memberUsage)
	if err != nil {
		return nil, err
	}
	leaseSecs, claimedAt := a.ci.config.LeaseSecs, time.Now()
	at := formatTime(claimedAt)
	var claimed *Claimed
	var waiting *ResourceWait
	var cacheWrite bool
	// Checked in the write: StopCI counts the running jobs in a write too, so
	// a claim it does not see gives out nothing; nor does one after
	// DeleteRunner deleted the runner, which looks for held attempts in its
	// write.
	err = a.Finish(ctx, func(context.Context) error {
		err := a.Store.Write(func(w *store.Writer) error {
			exists, err := w.Exists(store.Members, memberKey(runner))
			if err != nil || a.Stopping() || !a.ci.settings.CIEnabled(runner) || !exists {
				return err
			}
			claimRunner.RAMFresh = time.Since(reportedAt) <= ramReportMaxAge
			claimed, waiting, err = ClaimImages(w, *claimRunner, leaseSecs, at, func() ([]ClaimRunner, error) {
				return a.onlineAlternatives(&w.Reader, runner)
			})
			if err == nil && claimed != nil && limits.CacheMaxMiB > 0 {
				cacheWrite, err = KeepsCache(&w.Reader, &claimed.Attempt)
			}
			return err
		})
		if err == nil && claimed != nil {
			a.ci.notifySweep()
			a.Events.Publish("check", claimed.Attempt.RepoPath, claimed.Attempt.SHA)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	a.reportResourceWait(runner, reportedAt, waiting)
	if claimed == nil {
		return idle(), nil
	}
	x := &claimed.Attempt
	job := x.Job
	// Report indexing is hub-side, and runners do not need a new wire field.
	job.Artifacts = slices.Clone(job.Artifacts)
	for i := range job.Artifacts {
		job.Artifacts[i].JUnit = nil
	}
	var queued uint64
	if created, err := base.ParseRFC3339(x.CreatedAt); err == nil && claimedAt.After(created) {
		queued = uint64(claimedAt.Sub(created) / time.Second)
	}
	return &ClaimView{Execution: ci.ExecutionLimits{Limits: limits, ArtifactsMaxMiB: a.ci.config.Executor.ArtifactsMaxMiB},
		AttemptID: x.ID, Lease: claimed.Lease, ExpiresAt: claimed.ExpiresAt, LeaseSecs: leaseSecs,
		ReuseOnly: x.Allocation == nil, Repo: x.RepoPath, SHA: x.SHA, Attempt: x.Number, Job: job,
		VerifiedSHA: x.VerifiedSHA, CacheWrite: cacheWrite, Network: x.Network, QueuedSecs: queued,
		Reuse: claimed.Reuse, MemberKeep: memberKeep}, nil
}

// RunnerImages are the Hub's image archives with an image for architecture.
func (a *App) RunnerImages(c *caller, architecture *string) ([]ci.Archive, error) {
	if err := requireRunner(c); err != nil {
		return nil, err
	}
	archives, err := cifile.ListImages(string(a.Layout))
	if err != nil {
		return nil, errInternal(err)
	}
	return slices.DeleteFunc(archives, func(x ci.Archive) bool {
		return architecture == nil || !slices.ContainsFunc(x.Images, func(i ci.Image) bool { return i.Architecture == *architecture })
	}), nil
}

func (a *App) imageArchive(r *request, w http.ResponseWriter) {
	if err := requireRunner(r.caller); err != nil {
		writeError(w, err)
		return
	}
	path, err := cifile.ImagePath(string(a.Layout), r.path("id"))
	if err != nil {
		writeError(w, errInvalid("%s", err.Error()))
		return
	}
	file, err := os.Open(path)
	if err != nil {
		writeError(w, errNotFound("CI archive not found"))
		return
	}
	defer file.Close()
	w.WriteHeader(http.StatusOK)
	if _, err := io.Copy(w, file); err != nil {
		panic(http.ErrAbortHandler)
	}
}

// source streams the leased commit as a Git bundle: its history, and the
// tags whose commits it reaches, with the commit as the bundle's HEAD (a v2
// bundle is its header of refs and a pack of the objects they reach). A
// failure or the time limit while streaming cuts the connection, so the
// runner never takes a partial bundle for a whole one.
func (a *App) source(r *request, w http.ResponseWriter) {
	x, err := a.sourceAttempt(r)
	if err != nil {
		writeError(w, err)
		return
	}
	dir := a.Layout.RepoDir(x.RepoPath)
	tags, err := a.git.runOK(r.ctx(), dir, "for-each-ref", "--merged="+x.SHA, "--format=%(objectname) %(refname)", "refs/tags")
	if err != nil {
		writeError(w, err)
		return
	}
	header := "# v2 git bundle\n" + x.SHA + " HEAD\n"
	tips := x.SHA + "\n"
	for line := range strings.Lines(tags) {
		line = strings.TrimSuffix(line, "\n")
		header += line + "\n"
		object, _, _ := strings.Cut(line, " ")
		tips += object + "\n"
	}
	header += "\n"
	// pack-objects starts before the answer, so a Git that cannot start is
	// a 500, not a cut connection; the time limit runs from the transfer
	// slot.
	ctx, cancel := context.WithCancel(r.ctx())
	defer cancel()
	stream, err := a.packObjects(ctx, dir, tips)
	if err != nil {
		writeError(w, errInternal("cannot start git pack-objects: "+err.Error()))
		return
	}
	w.Header().Set("Content-Type", "application/x-git-bundle")
	w.WriteHeader(http.StatusOK)
	select {
	case a.transfers <- struct{}{}:
		defer func() { <-a.transfers }()
	case <-r.ctx().Done():
		cancel()
		_ = stream(header, io.Discard)
		return
	}
	limit := time.AfterFunc(time.Duration(a.Config.Limits.GitHTTPTimeoutSecs)*time.Second, cancel)
	defer limit.Stop()
	if err := stream(header, w); err != nil {
		panic(http.ErrAbortHandler)
	}
}

func (a *App) sourceAttempt(r *request) (*Attempt, error) {
	if err := requireRunner(r.caller); err != nil {
		return nil, err
	}
	lease, err := leaseOf(r)
	if err != nil {
		return nil, err
	}
	return a.leased(r.path("id"), lease)
}

// packObjects starts the isolated Git's pack of the objects tips reach. Git
// waits for its tips on stdin, doing nothing, until the returned stream
// gives them (once a transfer slot is held); the stream then writes header
// and the pack, and waits for Git. It must be called once, also when the
// answer is given up (ctx ended).
func (a *App) packObjects(ctx context.Context, dir, tips string) (func(header string, w io.Writer) error, error) {
	argv := []string{"--git-dir", dir, "pack-objects", "--revs", "--stdout", "-q", "--delta-base-offset"}
	cmd := base.Command(ctx, a.git.program, argv, runner.GitEnv(a.Layout.GitConfig(), nil), string(a.Layout))
	cmd.SysProcAttr, cmd.ExtraFiles = groupAttr(), a.git.extraFiles()
	cmd.Cancel = func() error { return stopGroup(cmd.Process) }
	cmd.WaitDelay = termGrace
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return func(header string, w io.Writer) error {
		// pack-objects reads every tip before it writes.
		_, err := io.WriteString(stdin, tips)
		if cerr := stdin.Close(); err == nil {
			err = cerr
		}
		if err == nil {
			_, err = io.WriteString(w, header)
		}
		if err == nil {
			_, err = io.Copy(w, stdout)
		}
		if err != nil {
			_ = stopGroup(cmd.Process)
		}
		if werr := cmd.Wait(); err == nil && (werr != nil || ctx.Err() != nil) {
			return errors.New("git pack-objects failed or timed out")
		}
		return err
	}, nil
}

// LeaseInput is the lease of a heartbeat.
type LeaseInput struct {
	Lease string `json:"lease"`
}

// HeartbeatView tells the runner whether to stop and when its lease ends.
type HeartbeatView struct {
	Cancel    bool    `json:"cancel"`
	ExpiresAt *string `json:"expires_at"`
}

// Heartbeat extends the runner's lease of attempt id.
func (a *App) Heartbeat(c *caller, id string, input LeaseInput) (*HeartbeatView, error) {
	if err := requireRunner(c); err != nil {
		return nil, err
	}
	if !ci.ValidAttemptID(id) {
		return nil, noLease(id)
	}
	leaseSecs, at := a.ci.config.LeaseSecs, now()
	x, err := write(a.Store, func(w *store.Writer) (*Attempt, error) { return Heartbeat(w, id, input.Lease, leaseSecs, at) })
	if err != nil {
		return nil, err
	}
	return &HeartbeatView{Cancel: x.CancelRequested, ExpiresAt: x.LeaseExpiresAt}, nil
}

// LogAppended is the log's size after an append.
type LogAppended struct {
	LogBytes  uint64 `json:"log_bytes"`
	Truncated bool   `json:"truncated"`
}

func (a *App) logAppend(r *request) (*LogAppended, error) {
	x, err := a.sourceAttempt(r)
	if err != nil {
		return nil, err
	}
	chunk, err := io.ReadAll(io.LimitReader(r.Body, logChunkMax+1))
	if err != nil || len(chunk) > logChunkMax {
		return nil, errTooLarge("A log chunk is at most %d bytes.", logChunkMax)
	}
	size, truncated, err := a.AppendLog(x.ID, chunk)
	if err != nil {
		return nil, err
	}
	return &LogAppended{size, truncated}, nil
}

// ArtifactStored is an uploaded artifact.
type ArtifactStored struct {
	Name  string `json:"name"`
	Bytes uint64 `json:"bytes"`
}

// artifactPut stores an artifact: a temporary file, synced, checked to be a
// zip archive, renamed into place, then recorded; the file goes when the
// record fails. The bytes never enter the database.
func (a *App) artifactPut(r *request) (*ArtifactStored, error) {
	x, err := a.sourceAttempt(r)
	if err != nil {
		return nil, err
	}
	lease, _ := leaseOf(r)
	name := r.path("name")
	if !validName(name) {
		return nil, errInvalid("'%s' is not a valid artifact name.", name)
	}
	if !slices.ContainsFunc(x.Job.Artifacts, func(d ci.ArtifactDef) bool { return d.Name == name }) {
		return nil, errInvalid("Job %s declares no artifact named %s.", x.Job.Name, name)
	}
	known := slices.ContainsFunc(x.Artifacts, func(m ArtifactMeta) bool { return m.Name == name })
	if len(x.Artifacts) >= maxArtifactsPerAttempt && !known {
		return nil, errTooLarge("Too many artifacts for one attempt.")
	}
	dir := a.ArtifactDir(x.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, errInternal(err)
	}
	temporary := filepath.Join(dir, fmt.Sprintf(".%s.%s.part", name, loopbackauth.RandomSecret(8)))
	size, err := a.receiveArtifact(r.Body, temporary)
	if err != nil {
		_ = os.Remove(temporary)
		return nil, err
	}
	path := a.ArtifactPath(x.ID, name)
	if err := os.Rename(temporary, path); err != nil {
		return nil, errInternal(err)
	}
	at := now()
	if err := a.Store.Write(func(w *store.Writer) error {
		return AddArtifact(w, x.ID, lease, ArtifactMeta{Name: name, Bytes: size}, at)
	}); err != nil {
		_ = os.Remove(path)
		return nil, err
	}
	return &ArtifactStored{name, size}, nil
}

// zipHeads are how a zip archive starts: a file entry, or the end of an
// empty archive.
var zipHeads = [][]byte{[]byte("PK\x03\x04"), []byte("PK\x05\x06")}

func (a *App) receiveArtifact(body io.Reader, path string) (uint64, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, errInternal(err)
	}
	defer file.Close()
	limit := a.ArtifactMax()
	var size uint64
	head := make([]byte, 0, 4)
	buf := make([]byte, 64<<10)
	for {
		n, err := body.Read(buf)
		if n > 0 {
			size += uint64(n)
			if size > limit {
				return 0, errTooLarge("An artifact is at most %d MiB.", limit>>20)
			}
			head = append(head, buf[:min(n, cap(head)-len(head))]...)
			if _, err := file.Write(buf[:n]); err != nil {
				return 0, errInternal(err)
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return 0, errInvalid("The artifact upload was cut off.")
		}
	}
	if err := file.Sync(); err != nil {
		return 0, errInternal(err)
	}
	if !slices.ContainsFunc(zipHeads, func(h []byte) bool { return bytes.Equal(head, h) }) {
		return 0, errInvalid("An artifact must be a zip archive.")
	}
	return size, nil
}

// FinishInput is how a runner ends its lease of an attempt.
type FinishInput struct {
	Lease         string               `json:"lease"`
	Conclusion    string               `json:"conclusion"`
	Details       *string              `json:"details,omitzero"`
	ImageDigest   *string              `json:"image_digest,omitzero"`
	PeakMemoryMiB *uint64              `json:"peak_memory_mib,omitzero"`
	Resources     *ci.AttemptResources `json:"resources,omitzero"`
	ReusedFrom    *string              `json:"reused_from,omitzero"`
	CacheKey      *string              `json:"cache_key,omitzero"`
	ReleasePoints []string             `json:"release_points,omitzero"`
}

// FinishAttempt records the result of attempt id, with the failing tests of
// its declared JUnit report; it runs to its end once started.
func (a *App) FinishAttempt(ctx context.Context, c *caller, id string, input FinishInput) (*AttemptView, error) {
	if err := requireRunner(c); err != nil {
		return nil, err
	}
	if !ci.ValidAttemptID(id) {
		return nil, noLease(id)
	}
	var finished *Attempt
	err := a.Finish(ctx, func(context.Context) error {
		var failed *[]string
		if input.ReusedFrom == nil && input.Conclusion != "deferred" {
			x, err := a.leased(id, input.Lease)
			if err != nil {
				return err
			}
			failed = a.readJUnit(x)
		}
		at := now()
		info := ci.ResultInfo{ImageDigest: input.ImageDigest, PeakMemoryMiB: input.PeakMemoryMiB, Resources: input.Resources,
			ReusedFrom: input.ReusedFrom, CacheKey: input.CacheKey}
		var err error
		finished, err = write(a.Store, func(w *store.Writer) (*Attempt, error) {
			x, err := Finish(w, id, input.Lease, input.Conclusion, input.Details, info, at)
			if err != nil {
				return nil, err
			}
			if failed != nil {
				if err := recordTestFailures(w, x, *failed); err != nil {
					return nil, err
				}
			}
			return RecordReportResults(w, x, input.ReleasePoints, failed)
		})
		if err != nil {
			return err
		}
		a.ci.attemptEnded()
		a.Events.Publish("check", finished.RepoPath, finished.SHA)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return a.attemptView(finished)
}

// ciRoutes are the CI's member and runner routes. `/runner/member-runs/*`
// are #649's; `/runner/clients/*` are runnerClientRoutes.
func (a *App) ciRoutes() []Route {
	member := loopbackauth.MemberSession
	return []Route{
		{"GET", "/repos/{repo}/test-failures", member, ok(func(r *request) ([]TestFailureView, error) {
			name := ""
			if n := r.get("name"); n != nil {
				name = *n
			}
			return a.TestFailures(r.caller, r.path("repo"), name)
		})},
		{"GET", "/repos/{repo}/jobs/{id}", member, ok(func(r *request) (*AttemptView, error) {
			_, x, err := a.attemptOf(r.caller, r.path("repo"), r.path("id"))
			if err != nil {
				return nil, err
			}
			return a.attemptView(x)
		})},
		{"GET", "/repos/{repo}/jobs/{id}/attempts", member, ok(func(r *request) ([]AttemptSummary, error) {
			return a.JobAttempts(r.caller, r.path("repo"), r.path("id"))
		})},
		{"GET", "/repos/{repo}/pulls/{number}/attempts", member, pullOK(func(r *request, n uint64) ([]AttemptSummary, error) {
			return a.PullAttempts(r.ctx(), r.caller, r.path("repo"), n)
		})},
		{"GET", "/repos/{repo}/jobs/{id}/log", member, ok(func(r *request) (*JobLogView, error) {
			tail := uint64(64 << 10)
			if t := r.get("tail_bytes"); t != nil {
				n, err := parseDecimal(*t)
				if err != nil {
					return nil, errInvalid("tail_bytes must be a number.")
				}
				tail = n
			}
			return a.JobLog(r.ctx(), r.caller, r.path("repo"), r.path("id"), tail)
		})},
		{"POST", "/repos/{repo}/jobs/{id}/retry", member, ok(func(r *request) (*AttemptView, error) {
			selection, err := decode[RunnerSelection](r)
			if err != nil {
				return nil, err
			}
			return a.RetryJob(r.ctx(), r.caller, r.path("repo"), r.path("id"), selection)
		})},
		{"POST", "/repos/{repo}/jobs/{id}/cancel", member, ok(func(r *request) (*AttemptView, error) {
			return a.CancelJob(r.caller, r.path("repo"), r.path("id"))
		})},
		{"GET", "/repos/{repo}/commits/{sha}/artifacts/{name}", member, a.artifactGet},
		{"GET", "/runner/images", member, ok(func(r *request) ([]ci.Archive, error) {
			return a.RunnerImages(r.caller, r.get("architecture"))
		})},
		{"GET", "/runner/images/{id}", member, a.imageArchive},
		{"GET", "/runner/health", member, ok(func(r *request) (*ci.RunnerHealth, error) { return a.runnerHealth(r.caller) })},
		{"POST", "/runner/cache", member, ok(func(r *request) (SortedMap[ci.CacheDecision], error) {
			ids, err := runnerBody[[]string](r)
			if err != nil {
				return nil, err
			}
			return a.runnerCache(r.caller, ids)
		})},
		{"POST", "/runner/claim", member, func(r *request, w http.ResponseWriter) {
			report, err := runnerBody[ci.RunnerReport](r)
			var work any
			if err == nil {
				work, err = a.Claim(r.ctx(), r.caller, report)
			}
			switch {
			case err != nil:
				writeError(w, err)
			case work == nil:
				w.WriteHeader(http.StatusNoContent)
			default:
				writeJSON(w, http.StatusOK, work)
			}
		}},
		{"GET", "/runner/attempts/{id}/source", member, a.source},
		{"POST", "/runner/attempts/{id}/heartbeat", member, ok(func(r *request) (*HeartbeatView, error) {
			input, err := runnerBody[LeaseInput](r)
			if err != nil {
				return nil, err
			}
			return a.Heartbeat(r.caller, r.path("id"), input)
		})},
		{"POST", "/runner/attempts/{id}/log", member, ok(a.logAppend)},
		{"PUT", "/runner/attempts/{id}/artifacts/{name}", member, ok(a.artifactPut)},
		{"POST", "/runner/attempts/{id}/finish", member, ok(func(r *request) (*AttemptView, error) {
			input, err := runnerBody[FinishInput](r)
			if err != nil {
				return nil, err
			}
			return a.FinishAttempt(r.ctx(), r.caller, r.path("id"), input)
		})},
	}
}
