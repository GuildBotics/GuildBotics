package branvil

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	guildbotics "guildbotics"
	"guildbotics/go/internal/branvil/cifile"
	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/runner/executor"
)

// The CI service (Rust's `ci::Ci`). The merge path, the checks endpoints and
// the ref-change handling talk to CI only through these methods; the
// runner talks to it through the runner API (ci_api.go).
//
//   - The pipeline (`.guildbotics-ci.toml`) is read from the commit itself,
//     for a tip of the default branch and a pull request head alike. What a
//     head cannot change is the repository's settings: the required checks
//     and `ci_network`.
//   - Runs and attempts live in the store (ci_queue.go); logs and artifacts
//     are files under `<data>/ci/` (ci_files.go).
//   - A background loop expires leases, fails queued work when no runner
//     shows up, admits waiting runs, registers every wanted tip again (a run
//     a crash or a failed registration missed, a run recorded with another
//     pipeline), and applies retention.

// requiredCache is how many pairs' required jobs are remembered.
const requiredCache = 4096

// ramReportMaxAge: runners poll every two seconds; leave room for an
// inventory refresh, but stop relying on free memory samples well before a
// runner is considered absent.
const ramReportMaxAge = 15 * time.Second

// HubRunnerName is the Hub's own supervised runner.
const HubRunnerName = cifile.AutoRunner

// PullRequired is what a pull request from a head into a base must pass.
// The base decides, so a head cannot exempt itself.
type PullRequired struct {
	// Names are required of this head. A pipeline that cannot be judged
	// requires the `pipeline` check, which no job can satisfy.
	Names []string
	// Removed are required by the base and no longer after merging this head.
	Removed []string
	// pipelineProblem is why the `pipeline` check fails for this pair, when
	// the head's own run cannot say.
	pipelineProblem *string
}

// HubRunner is how the service runs and equips the Hub's own runner; the
// host sets it with SetHubRunner before it calls SuperviseHubRunner.
type HubRunner struct {
	// Program is the executable whose `runner` command the supervised child
	// runs (`<program> runner --url … --data-dir … --config …`).
	Program string
	// Env is the child's environment, built by the host; the supervisor
	// adds the runner's token and drops any failpoint.
	Env []string
	// Executor is the Hub runner's image cache and microVMs, labelled with
	// runner; nil gives one without a runtime.
	Executor func(runner string) *executor.Microsandbox
}

// runnerSeen is what the service last heard from a runner, kept in memory:
// a restarted service learns it again from the runner's next request.
type runnerSeen struct {
	name, displayName string
	lastSeenAt        string
	report            ci.RunnerReport
	resourceWait      *ResourceWait
	// seen is on the monotonic clock.
	seen time.Time
	// disconnected: a timeout has been logged or the supervisor stopped the
	// runner.
	disconnected bool
}

func (s *runnerSeen) online(absent time.Duration) bool {
	return !s.disconnected && time.Since(s.seen) <= absent
}

func (s *runnerSeen) markAbsent(log *slog.Logger, absent time.Duration) {
	if !s.disconnected && !s.online(absent) {
		s.disconnected = true
		log.Info("CI: runner disconnected", "runner", s.displayName, "runner_id", s.name, "last_seen_at", s.lastSeenAt)
	}
}

func acceptsWork(report *ci.RunnerReport, limits ci.JobLimits, memberUsage ci.Usage) bool {
	return report.Accept && report.CanRun() && max(report.RunningJobs, memberUsage.Slots) < uint64(limits.MaxJobs)
}

// ciService is the CI's state beside the App.
type ciService struct {
	config   ci.Config
	settings *cifile.Control
	hub      HubRunner
	log      *slog.Logger
	// started is on the monotonic clock.
	started time.Time

	mu      sync.Mutex
	runners map[string]*runnerSeen
	// required is what each (repository, head, base) requires, which never
	// changes for a triple.
	required map[[3]string]PullRequired

	// stopping is set once by stopCI: when the wait for the running jobs
	// ends.
	stopping atomic.Pointer[string]
	// sweepChanged holds one wake-up for the sweep loop (a Notify's permit).
	sweepChanged chan struct{}
	// ended is closed (and replaced) whenever an attempt ends; a waiter takes
	// it before it reads the state it waits on.
	endedMu sync.Mutex
	ended   chan struct{}
	// logMu serializes log appends (one file per attempt, small writes).
	logMu sync.Mutex
	// runnerSettings serializes a runner's own job resources in
	// `config.toml` with the runner's deletion, from the member check to the
	// file: resources saved for a runner being deleted are never left for
	// one that joins again under its name.
	runnerSettings sync.Mutex
	// admission serializes claims with the runner's deletion.
	admission sync.Mutex
	// historyReads counts JobHistory's reads of Git, which the tests check
	// happen only when an order is needed.
	historyReads atomic.Int64
}

// ciConfig is the `[ci]` table of the configuration, validated by
// LoadConfig.
func (c *Config) ciConfig() ci.Config {
	config, err := ci.ParseConfig(c.CI)
	if err != nil {
		return ci.DefaultConfig()
	}
	return config
}

func newCIService(cfg *Config) *ciService {
	config := cfg.ciConfig()
	return &ciService{
		config: config,
		settings: cifile.NewControl(cfg.File, config, func(text []byte) error {
			_, err := ParseConfigText(text)
			return err
		}),
		log:          slog.Default(),
		started:      time.Now(),
		runners:      map[string]*runnerSeen{},
		required:     map[[3]string]PullRequired{},
		sweepChanged: make(chan struct{}, 1),
		ended:        make(chan struct{}),
	}
}

// SetHubRunner sets how the Hub's own runner runs. The host sets it after
// the service has started serving, so it is read under the lock.
func (a *App) SetHubRunner(h HubRunner) {
	a.ci.mu.Lock()
	defer a.ci.mu.Unlock()
	a.ci.hub = h
}

// hubRunner is how the Hub's own runner runs.
func (a *App) hubRunner() HubRunner {
	a.ci.mu.Lock()
	defer a.ci.mu.Unlock()
	return a.ci.hub
}

// CISettings are what the owner changes from Settings → CI.
func (a *App) CISettings() *cifile.Control { return a.ci.settings }

// hubExecutor is the Hub runner's executor labelled with runner.
func (a *App) hubExecutor(runner string) *executor.Microsandbox {
	if hub := a.hubRunner(); hub.Executor != nil {
		return hub.Executor(runner)
	}
	home := ""
	if a.ci.config.Microsandbox.Home != nil {
		home = *a.ci.config.Microsandbox.Home
	}
	return executor.NewMicrosandbox(executor.Options{Home: home, Runner: runner,
		RuntimeError: errors.New("this host gives the Hub runner no runtime")})
}

// ciMessage is the English text of a CI notice; the GUI renders its own
// language from the same catalog.
func ciMessage(key string) string {
	ciMessagesOnce.Do(func() {
		data, err := guildbotics.Assets.ReadFile("guildbotics/templates/locales/integrations/branvil/ci.json")
		if err == nil {
			err = json.Unmarshal(data, &ciMessages)
		}
		if err != nil {
			panic(fmt.Sprintf("CI message catalog: %v", err))
		}
	})
	text, ok := ciMessages["en"][key]
	if !ok {
		panic("CI message key " + key)
	}
	return text
}

var (
	ciMessagesOnce sync.Once
	ciMessages     map[string]map[string]string
)

// StopArchived ends the CI work of a repository being archived, in its
// archiving transaction: unfinished attempts stop and waiting runs leave
// the queue and failure narrowing ends. Nothing new
// registers (register).
func StopArchived(w *store.Writer, repo *Repo, at string) error {
	if err := StopRepo(w, repo.ID, "The repository was archived.", at); err != nil {
		return err
	}
	return abandonNarrowings(w, repo.ID, at)
}

// DefaultJobs are the jobs of the pipeline on the tip of repo's default
// branch (none without a valid one).
func (a *App) DefaultJobs(ctx context.Context, repo *Repo) []ci.JobDef {
	out, err := a.git.run(ctx, a.Layout.RepoDir(repo.Path), "rev-parse", "--verify", "-q", "refs/heads/"+repo.DefaultBranch+"^{commit}")
	if err != nil || !out.ok() {
		return nil
	}
	pipeline, err := a.readPipeline(ctx, repo, strings.TrimSpace(out.text()))
	if err != nil {
		return nil
	}
	return pipeline.JobList()
}

func (a *App) jobURL(repoPath, id string) string { return itemURL(a.BaseURL, repoPath, "jobs", id) }

// publishChecks tells the sweep and the stop that attempts changed, and the
// clients which commits' checks did.
func (a *App) publishChecks(changed [][2]string) {
	if len(changed) > 0 {
		a.ci.notifySweep()
		a.ci.attemptEnded()
	}
	for _, c := range changed {
		a.Events.Publish("check", c[0], c[1])
	}
}

func (s *ciService) notifySweep() {
	select {
	case s.sweepChanged <- struct{}{}:
	default:
	}
}

// attemptEnded wakes the ones that wait for an attempt to end.
func (s *ciService) attemptEnded() {
	s.endedMu.Lock()
	defer s.endedMu.Unlock()
	close(s.ended)
	s.ended = make(chan struct{})
}

// endedSignal is closed when the next attempt ends; take it before reading
// the state to wait on.
func (s *ciService) endedSignal() <-chan struct{} {
	s.endedMu.Lock()
	defer s.endedMu.Unlock()
	return s.ended
}

// reusedFrom is where a's reused result was actually executed, nil when it
// was not reused.
func (a *App) reusedFrom(at *Attempt, source *Source) *ReusedFrom {
	if at.ReusedFrom == nil || source.Basis == nil {
		return nil
	}
	return &ReusedFrom{AttemptID: *at.ReusedFrom, URL: a.jobURL(at.RepoPath, *at.ReusedFrom),
		SHA: source.Attempt.SHA, Basis: *source.Basis}
}

func (a *App) checkOf(at *Attempt, result *Source) CICheck {
	names := []string{}
	if !result.Attempt.ArtifactsPruned {
		for _, x := range result.Attempt.Artifacts {
			names = append(names, x.Name)
		}
	}
	return CICheck{PathSkip: clonePtr(at.PathSkip), Name: at.Job.Name, Status: at.Status,
		Conclusion: clonePtr(at.Conclusion), AttemptID: ptr(at.ID), Attempt: ptr(at.Number), Runner: clonePtr(at.Runner),
		RetryDecision: clonePtr(at.RetryDecision), RetryWait: a.retryWait(at), DetailsURL: ptr(a.jobURL(at.RepoPath, at.ID)),
		Details: at.DisplayDetails(), CIDisabledRunners: at.CIDisabledRunners, ArtifactNames: names,
		ReusedFrom: a.reusedFrom(at, result), StartedAt: clonePtr(at.StartedAt), FinishedAt: clonePtr(at.FinishedAt)}
}

// Estimate fills ExpectedSecs of the running attempts among checks of sha:
// how long the same job last took where it succeeded on the commit or the
// nearest of its first-parent ancestors (EstimateDepth commits in all).
// Without one (or when Git cannot say), the checks have none.
func (a *App) Estimate(ctx context.Context, repo *Repo, sha string, checks []CICheck) {
	running := func(c *CICheck) bool { return c.Recorded() && c.Status == "in_progress" }
	if !slices.ContainsFunc(checks, func(c CICheck) bool { return running(&c) }) {
		return
	}
	if history := a.JobHistory(ctx, repo, sha); history != nil {
		for i := range checks {
			if running(&checks[i]) {
				if took, ok := history.Took[checks[i].Name]; ok {
					checks[i].ExpectedSecs = ptr(took)
				}
			}
		}
	}
}

// OrderChecks: started checks follow execution time; queued checks follow
// the queue's priority, reuse candidates, and admission sequence before
// runner selection.
func (a *App) OrderChecks(checks []CICheck) error {
	positions, err := read(a.Store, func(r *store.Reader) (map[string]int, error) {
		jobs, err := ScheduledJobs(r, false)
		positions := map[string]int{}
		for i, j := range jobs {
			positions[j.Attempt.ID] = i
		}
		return positions, err
	})
	if err != nil {
		return err
	}
	slices.SortStableFunc(checks, func(x, y CICheck) int {
		return compareCheckOrder(checkOrder(&x, positions), checkOrder(&y, positions))
	})
	return nil
}

type checkRank struct {
	group    int
	at       string
	position int
}

func checkOrder(c *CICheck, positions map[string]int) checkRank {
	if c.StartedAt != nil {
		return checkRank{0, *c.StartedAt, 0}
	}
	if c.FinishedAt != nil {
		return checkRank{0, *c.FinishedAt, 0}
	}
	if c.Status != "queued" {
		return checkRank{1, "", 0}
	}
	if c.AttemptID != nil {
		if p, ok := positions[*c.AttemptID]; ok {
			return checkRank{2, "", p}
		}
	}
	return checkRank{3, "", int(^uint(0) >> 1)}
}

func compareCheckOrder(x, y checkRank) int {
	if x.group != y.group {
		return x.group - y.group
	}
	if c := strings.Compare(x.at, y.at); c != 0 {
		return c
	}
	return x.position - y.position
}

// headChecksBeforeVerification are the checks sha had before a protected
// branch's verification ran on it: its checks when no protected branch
// asked for its run, the checks kept from before the verification when
// one did, and none (nil) when those were not kept.
func (a *App) headChecksBeforeVerification(ctx context.Context, repo *Repo, sha string) (*CIChecks, error) {
	run, err := read(a.Store, func(r *store.Reader) (*Run, error) { return GetRun(r, repo.ID, sha) })
	if err != nil {
		return nil, err
	}
	if run == nil || len(run.ProtectedBranches) == 0 {
		checks, err := a.HeadChecks(ctx, repo, sha)
		return &checks, err
	}
	if run.BeforeVerification == nil {
		return nil, nil
	}
	checks := []CICheck{}
	for _, prior := range *run.BeforeVerification {
		r := prior.Result
		c := CICheck{Name: r.Name, Status: r.Status, Conclusion: r.Conclusion, AttemptID: r.AttemptID,
			Attempt: r.Attempt, PathSkip: r.PathSkip, ArtifactNames: []string{}}
		if reuse := prior.Reuse; reuse != nil {
			c.ReusedFrom = &ReusedFrom{AttemptID: reuse.AttemptID, URL: a.jobURL(repo.Path, reuse.AttemptID),
				SHA: reuse.SHA, Basis: reuse.Basis}
		}
		checks = append(checks, c)
	}
	return &CIChecks{Checks: checks, RunRegistered: true, ChecksExpected: run.Pipeline.State != PipelineAbsent}, nil
}

// HeadChecks are the checks of sha in repo: the latest attempt of every job
// of the commit's run. Only attempts of the run's current job definitions
// count. Nothing here ever reports success without a successful attempt of
// that commit.
func (a *App) HeadChecks(ctx context.Context, repo *Repo, sha string) (CIChecks, error) {
	type state struct {
		run           *Run
		latest        []Attempt
		sources       map[string]Source
		priority      *Priority
		recoveries    map[string]*RunnerRecovery
		queuedDetails map[string]*string
	}
	// Attempts of a job the pipeline no longer has, or had with another
	// definition, are history, not checks.
	s, err := read(a.Store, func(r *store.Reader) (*state, error) {
		s := &state{sources: map[string]Source{}, recoveries: map[string]*RunnerRecovery{}, queuedDetails: map[string]*string{}}
		run, err := GetRun(r, repo.ID, sha)
		if err != nil || run == nil {
			return s, err
		}
		s.run = run
		if run.Pipeline.State == PipelineJobs {
			if s.latest, err = CurrentAttempts(r, repo.ID, sha, run.Pipeline.Jobs); err != nil {
				return nil, err
			}
		}
		var history []Attempt
		if slices.ContainsFunc(s.latest, func(x Attempt) bool { return x.Number > 1 && x.concluded("success") }) {
			if history, err = AttemptsOf(r, repo.ID, sha); err != nil {
				return nil, err
			}
		}
		schedule := newSnapshot(nil)
		for i := range s.latest {
			x := &s.latest[i]
			source, err := sourceOf(r, x)
			if err != nil {
				return nil, err
			}
			s.sources[x.ID] = source
			if x.Status == "queued" {
				p, err := schedule.classOf(r, x)
				if err != nil {
					return nil, err
				}
				s.queuedDetails[x.ID] = p.Details(x.DisplayDetails(), false)
			}
			if recovery := x.RunnerRecovery(history); recovery != nil {
				s.recoveries[x.ID] = recovery
			}
		}
		p, err := RunClass(r, run)
		s.priority = &p
		return s, err
	})
	if err != nil {
		return CIChecks{}, err
	}
	if s.run == nil {
		// An unreadable pipeline is expected rather than "no checks".
		pipeline, err := a.readPipeline(ctx, repo, sha)
		expected := err != nil || pipeline.State != PipelineAbsent
		return CIChecks{Checks: []CICheck{}, ChecksExpected: expected}, nil
	}
	report := a.runChecks(s.run, s.latest, s.sources)
	for i := range report.Checks {
		if id := report.Checks[i].AttemptID; id != nil {
			report.Checks[i].RunnerRecovery = s.recoveries[*id]
		}
	}
	if slices.ContainsFunc(report.Checks, func(c CICheck) bool { return c.Status == "queued" && !c.Recorded() }) {
		order := a.AdmissionOrder(ctx, repo, sha, &s.run.Pipeline)
		position := func(c CICheck) int {
			if i := slices.Index(order, c.Name); i >= 0 {
				return i
			}
			return int(^uint(0) >> 1)
		}
		slices.SortStableFunc(report.Checks, func(x, y CICheck) int { return position(x) - position(y) })
	}
	for i := range report.Checks {
		c := &report.Checks[i]
		if c.Status != "queued" {
			continue
		}
		if c.AttemptID != nil {
			c.Details = s.queuedDetails[*c.AttemptID]
		} else {
			c.Details = s.priority.Details(c.Details, s.run.Waiting)
		}
	}
	return report, nil
}

// runChecks are the checks of a registered run. A protected branch's run
// requeues another tree's reuse by paths; while it waits for room, the job
// is pending.
func (a *App) runChecks(run *Run, latest []Attempt, sources map[string]Source) CIChecks {
	protected := run.CacheScope == "protected"
	var kept []Attempt
	for _, x := range latest {
		source := sources[x.ID]
		if !protected || source.Basis == nil || *source.Basis != ci.BasisPaths {
			kept = append(kept, x)
		}
	}
	return RunChecks(run, kept, int(a.ci.config.QueueMax), func(x *Attempt) CICheck {
		source := sources[x.ID]
		return a.checkOf(x, &source)
	})
}

// PullRequiredOf is what a pull request from head into base must pass, the
// same for every read of the pair.
func (a *App) PullRequiredOf(ctx context.Context, repo *Repo, head, base string) (PullRequired, error) {
	key := [3]string{repo.ID, head, base}
	a.ci.mu.Lock()
	found, ok := a.ci.required[key]
	a.ci.mu.Unlock()
	if ok {
		return found, nil
	}
	found, err := a.judgeRequired(ctx, repo, head, base)
	if err != nil {
		return PullRequired{}, err
	}
	a.ci.mu.Lock()
	defer a.ci.mu.Unlock()
	if len(a.ci.required) >= requiredCache {
		clear(a.ci.required)
	}
	a.ci.required[key] = found
	return found, nil
}

// judgeRequired: the base decides what is required, and the merge result
// decides what a head removes: a job the merge would keep stays required of
// the head even if the head has not merged it yet. A head whose pipeline is
// missing or invalid removes nothing. An invalid base can be repaired only
// by a head whose merge leaves a valid pipeline, with the owner's approval,
// since the base can no longer say what it requires.
func (a *App) judgeRequired(ctx context.Context, repo *Repo, head, base string) (PullRequired, error) {
	unknown := PullRequired{Names: []string{"pipeline"}, Removed: []string{}, pipelineProblem: ptr(fmt.Sprintf(
		"The required checks of the base are unknown: its %s is invalid or the branch is gone.", PipelinePath))}
	if base == "" {
		return unknown, nil
	}
	dir := a.Layout.RepoDir(repo.Path)
	atHead := RequiredJobs{Absent: true}
	var merged *RequiredJobs
	if head != "" {
		var err error
		if atHead, err = ReadRequired(ctx, a.git, dir, head); err != nil {
			return PullRequired{}, err
		}
		if merged, err = a.requiredAfterMerge(ctx, repo, head, base); err != nil {
			return PullRequired{}, err
		}
	}
	atBase, err := ReadRequired(ctx, a.git, dir, base)
	if err != nil {
		return PullRequired{}, err
	}
	headJobs := !atHead.Absent && !atHead.Invalid
	mergedJobs := merged != nil && !merged.Absent && !merged.Invalid
	if atBase.Invalid {
		if headJobs && mergedJobs {
			// Named with the base: an approval covers this invalid file only.
			return PullRequired{Names: append([]string{}, merged.Jobs...), Removed: []string{"pipeline@" + base[:min(len(base), 12)]}}, nil
		}
		return unknown, nil
	}
	wanted := append([]string{}, atBase.Jobs...)
	switch {
	case headJobs && mergedJobs:
		required := PullRequired{Names: []string{}, Removed: []string{}}
		for _, name := range wanted {
			if slices.Contains(merged.Jobs, name) {
				required.Names = append(required.Names, name)
			} else {
				required.Removed = append(required.Removed, name)
			}
		}
		return required, nil
	case atHead.Invalid:
		return PullRequired{Names: append(wanted, "pipeline"), Removed: []string{}}, nil
	case merged != nil && merged.Invalid:
		return PullRequired{Names: append(wanted, "pipeline"), Removed: []string{},
			pipelineProblem: ptr(fmt.Sprintf("Merging this head would leave an invalid %s.", PipelinePath))}, nil
	}
	return PullRequired{Names: wanted, Removed: []string{}}, nil
}

// requiredAfterMerge is what the result of merging head into base requires;
// nil when they do not merge.
func (a *App) requiredAfterMerge(ctx context.Context, repo *Repo, head, base string) (*RequiredJobs, error) {
	dir := a.Layout.RepoDir(repo.Path)
	out, err := a.git.run(ctx, dir, "merge-base", base, head)
	if err != nil {
		return nil, err
	}
	switch out.Status {
	case 0:
	case 1:
		return nil, nil
	default:
		return nil, errInternal(fmt.Sprintf("finding the merge base of %s and %s: %s", head, base, strings.TrimSpace(out.Stderr)))
	}
	tree, _, err := a.git.mergeTree(ctx, dir, base, head, false)
	if err != nil || tree == "" {
		return nil, err
	}
	required, err := ReadRequired(ctx, a.git, dir, tree)
	return &required, err
}

// Require makes the checks of head answer for required: an entry for each
// required check the head does not have, and a queued one for a required
// job skipped as post-merge only. No base requires a job it runs only after
// merge, so that skip was decided for an earlier base, and selecting the
// head for the current one runs the job. The run's record does not change.
func (a *App) Require(ctx context.Context, repo *Repo, head string, report *CIChecks, required *PullRequired) error {
	for i := range report.Checks {
		c := &report.Checks[i]
		if slices.Contains(required.Names, c.Name) && c.PathSkip != nil && c.PathSkip.Reason == SkipPostMerge {
			*c = placeholder(c.Name, "queued", nil, fmt.Sprintf(
				"%s was skipped as post-merge only for an earlier base; it runs once the head is selected for the current base.", c.Name))
		}
	}
	has := func(name string) bool {
		return slices.ContainsFunc(report.Checks, func(c CICheck) bool { return c.Name == name })
	}
	if why := required.pipelineProblem; why != nil && !has("pipeline") {
		report.Checks = append(report.Checks, placeholder("pipeline", "completed", ptr("failure"), *why))
		report.ChecksExpected = true
	}
	var missing []string
	for _, name := range required.Names {
		if !has(name) {
			missing = append(missing, name)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	report.ChecksExpected = true
	run, err := read(a.Store, func(r *store.Reader) (*Run, error) { return GetRun(r, repo.ID, head) })
	if err != nil {
		return err
	}
	for _, name := range missing {
		var c CICheck
		switch {
		case run == nil:
			c = placeholder(name, "queued", nil, "No CI run is registered for this commit yet.")
		case run.Pipeline.State == PipelineAbsent:
			c = placeholder(name, "completed", ptr("failure"),
				fmt.Sprintf("%s has no %s, so the required check %s cannot run.", head, PipelinePath, name))
		case run.Pipeline.State == PipelineInvalid:
			c = placeholder(name, "completed", ptr("failure"),
				fmt.Sprintf("The pipeline is invalid, so the required check %s cannot run.", name))
		default:
			c = placeholder(name, "completed", ptr("failure"),
				fmt.Sprintf("The %s of %s defines no job named %s.", PipelinePath, head, name))
		}
		report.Checks = append(report.Checks, c)
	}
	return nil
}

// readPipeline reads the pipeline of commit sha.
func (a *App) readPipeline(ctx context.Context, repo *Repo, sha string) (PipelineState, error) {
	return ReadPipeline(ctx, a.git, a.Layout.RepoDir(repo.Path), sha)
}

// ciRef is the branch of a ref that requests CI: only public branch refs do.
func ciRef(refname string) (string, bool) { return strings.CutPrefix(refname, "refs/heads/") }

// consider registers CI of sha for branch when the branch wants CI: the
// head of an open pull request. The pipeline is the commit's own. The
// caller holds the repository lock.
func (a *App) consider(ctx context.Context, repo *Repo, refname, sha string) (bool, error) {
	branch, ok := ciRef(refname)
	if !ok || branch == repo.DefaultBranch {
		return false, nil
	}
	open, err := read(a.Store, func(r *store.Reader) (bool, error) {
		raws, err := r.PrefixRaw(store.IxOpenPulls, store.Key{}.S(repo.ID).S(branch), nil, 1)
		return len(raws) > 0, err
	})
	if err != nil || !open {
		return false, err
	}
	reg, err := a.registration(ctx, repo, branch, sha)
	if err != nil {
		return false, err
	}
	return a.register(ctx, repo, sha, reg)
}

func (a *App) registration(ctx context.Context, repo *Repo, branch, sha string) (Registration, error) {
	pipeline, err := a.readPipeline(ctx, repo, sha)
	if err != nil {
		return Registration{}, err
	}
	selection, err := a.SelectJobs(ctx, repo, sha, &pipeline, repo.IsProtected(branch))
	if err != nil {
		return Registration{}, err
	}
	inputs, err := a.JobInputs(ctx, repo, sha, &pipeline)
	if err != nil {
		return Registration{}, err
	}
	tree, err := a.git.runOK(ctx, a.Layout.RepoDir(repo.Path), "rev-parse", sha+"^{tree}")
	if err != nil {
		return Registration{}, err
	}
	return Registration{Inputs: inputs, Selection: selection, Repo: repo.ID, RepoPath: repo.Path, SHA: sha,
		Tree: ptr(strings.TrimSpace(tree)), Branch: branch, Protected: repo.IsProtected(branch),
		Pipeline: pipeline, Network: repo.CINetwork}, nil
}

func (a *App) register(ctx context.Context, repo *Repo, sha string, reg Registration) (bool, error) {
	needsOrder, err := read(a.Store, func(r *store.Reader) (bool, error) {
		run, err := GetRun(r, repo.ID, sha)
		if err != nil || run == nil {
			return run == nil, err
		}
		if run.Waiting {
			return false, nil
		}
		run.Pipeline, run.Selection = reg.Pipeline, reg.Selection
		if reg.Protected {
			run.CacheScope, run.Selection = "protected", nil
		}
		jobs, err := jobsToRun(r, run)
		return len(jobs) > 0, err
	})
	if err != nil {
		return false, err
	}
	if needsOrder {
		reg.Order = a.AdmissionOrder(ctx, repo, sha, &reg.Pipeline)
	}
	queueMax, at := int(a.ci.config.QueueMax), now()
	changed, err := write(a.Store, func(w *store.Writer) (*bool, error) {
		// Read here: archiving commits in a transaction of its own.
		current, err := repoByID(&w.Reader, repo.ID)
		if err != nil || current.Archived {
			return nil, err
		}
		changed, err := Register(w, reg, queueMax, at)
		return &changed, err
	})
	if err != nil || changed == nil {
		return false, err
	}
	if err := a.writeSkipLogs(repo, sha); err != nil {
		return false, err
	}
	return *changed, nil
}

// onRefChanges is called once per batch of ref changes Branvil recorded
// (push, merge, startup rescan), after the database reflects them, under
// the repository lock. Older commits a branch left are superseded; new
// open pull request heads get a run.
func (a *App) onRefChanges(ctx context.Context, repo *Repo, changes []refChange) {
	if err := a.applyRefChanges(ctx, repo, changes); err != nil {
		// The reconciler registers what this missed.
		slog.Error(fmt.Sprintf("CI registration for %s failed: %v", repo.Path, appError(err).Message))
	}
}

func (a *App) applyRefChanges(ctx context.Context, repo *Repo, changes []refChange) error {
	left := false
	// Attach new owners before dropping old ones in the same ref batch. In
	// particular a merged head's queued jobs must survive its deletion.
	for _, c := range changes {
		branch, ok := ciRef(c.Ref)
		if !ok || c.New == zeroSHA {
			continue
		}
		// A failed registration does not hold up the other changes; the
		// reconciler retries it.
		changed, err := a.consider(ctx, repo, c.Ref, c.New)
		switch {
		case err != nil:
			slog.Error(fmt.Sprintf("CI registration of %s %s %s failed: %s", repo.Path, branch, c.New, appError(err).Message))
		case changed:
			a.publishChecks([][2]string{{repo.Path, c.New}})
		}
	}
	if _, err := a.advanceVerification(ctx, repo, false); err != nil {
		slog.Error(fmt.Sprintf("CI verification of %s failed: %s", repo.Path, appError(err).Message))
	}
	for _, c := range changes {
		branch, ok := ciRef(c.Ref)
		if !ok || c.Old == zeroSHA {
			continue
		}
		by := c.New
		if c.New == zeroSHA {
			by = "a deletion of the branch"
		}
		at := now()
		gone, err := write(a.Store, func(w *store.Writer) (bool, error) { return BranchLeft(w, repo.ID, c.Old, branch, by, at) })
		if err != nil {
			return err
		}
		if gone {
			left = true
			a.publishChecks([][2]string{{repo.Path, c.Old}})
		}
	}
	if left {
		a.admitWaiting(ctx)
	}
	_, err := a.advanceVerification(ctx, repo, false)
	return err
}

// onPullOpened registers a run of a pull request's head when it is opened,
// reopened, or its links change. Called outside an operation.
func (a *App) onPullOpened(ctx context.Context, repo *Repo, head string) {
	err := a.Locked(ctx, repo.ID, func(ctx context.Context) error {
		tips, err := a.git.branchTips(ctx, a.Layout.RepoDir(repo.Path))
		if err != nil {
			return err
		}
		sha, ok := tips[head]
		if !ok {
			return nil
		}
		changed, err := a.consider(ctx, repo, "refs/heads/"+head, sha)
		if err == nil && changed {
			a.publishChecks([][2]string{{repo.Path, sha}})
		}
		return err
	})
	if err != nil {
		slog.Error(fmt.Sprintf("CI registration for %s %s failed: %s", repo.Path, head, appError(err).Message))
	}
}

// ReconcileCI registers every open pull request head again: a run that is
// missing (a crash between a push and its registration, a failed
// registration) is created, and a run whose recorded pipeline is not the
// commit's own gets it. Returns how many runs changed.
func (a *App) ReconcileCI(ctx context.Context) (int, error) {
	repos, err := read(a.Store, func(r *store.Reader) ([]Repo, error) { return store.PrefixAll[Repo](r, store.Repos, nil) })
	if err != nil {
		return 0, err
	}
	registered := 0
	for _, repo := range repos {
		err := a.Locked(ctx, repo.ID, func(ctx context.Context) error {
			// Read again under the lock, which archiving takes.
			current, err := read(a.Store, func(r *store.Reader) (*Repo, error) { return repoByID(r, repo.ID) })
			if err != nil {
				return err
			}
			count, err := a.reconcileLocked(ctx, current)
			registered += count
			return err
		})
		if err != nil {
			if ctx.Err() != nil {
				return registered, ctx.Err()
			}
			slog.Warn(fmt.Sprintf("CI: reconciling repository %s failed (retried in a minute): %s", repo.ID, appError(err).Message))
		}
	}
	return registered, nil
}

func (a *App) reconcileLocked(ctx context.Context, repo *Repo) (int, error) {
	registered := 0
	tips, err := a.git.allRefs(ctx, a.Layout.RepoDir(repo.Path))
	if err != nil {
		return 0, err
	}
	wanted, err := read(a.Store, func(r *store.Reader) ([]string, error) {
		raws, err := r.PrefixRaw(store.IxOpenPulls, store.Key{}.S(repo.ID), nil, store.NoLimit)
		var heads []string
		for _, raw := range raws {
			if fields, ok := store.DecodeKey(raw.Key, "sss"); ok {
				heads = append(heads, "refs/heads/"+fields[1].Str)
			}
		}
		return heads, err
	})
	if err != nil {
		return 0, err
	}
	count, err := a.advanceVerification(ctx, repo, true)
	if err != nil {
		slog.Warn(fmt.Sprintf("CI: verifying %s failed (retried in a minute): %s", repo.Path, appError(err).Message))
	}
	registered += count
	if err := a.advanceNarrowings(ctx, repo); err != nil {
		slog.Warn(fmt.Sprintf("CI: narrowing %s failed (retried in a minute): %s", repo.Path, appError(err).Message))
	}
	slices.Sort(wanted)
	for _, branch := range slices.Compact(wanted) {
		sha, ok := tips[branch]
		if !ok {
			continue
		}
		changed, err := a.consider(ctx, repo, branch, sha)
		switch {
		case err != nil:
			slog.Warn(fmt.Sprintf("CI: registering %s %s %s failed (retried in a minute): %s", repo.Path, branch, sha, appError(err).Message))
		case changed:
			slog.Warn(fmt.Sprintf("CI: reconciled the run of %s %s %s", repo.Path, branch, sha))
			registered++
			a.publishChecks([][2]string{{repo.Path, sha}})
		}
	}
	return registered, nil
}

// admitWaiting admits the waiting runs that fit now.
func (a *App) admitWaiting(ctx context.Context) {
	queueMax, at := int(a.ci.config.QueueMax), now()
	candidates, err := read(a.Store, func(r *store.Reader) ([]Run, error) { return WaitingCandidates(r, queueMax) })
	if err != nil {
		slog.Error(fmt.Sprintf("CI: reading waiting candidates failed: %s", appError(err).Message))
		return
	}
	orders := AdmissionOrders{}
	for _, run := range candidates {
		repo, err := read(a.Store, func(r *store.Reader) (*Repo, error) {
			var repo Repo
			found, err := r.Get(store.Repos, idKey(run.Repo), &repo)
			if !found {
				return nil, err
			}
			return &repo, err
		})
		switch {
		case err != nil:
			slog.Warn(fmt.Sprintf("CI: reading waiting repository failed: %s", appError(err).Message))
		case repo != nil:
			orders[[2]string{run.Repo, run.SHA}] = a.AdmissionOrder(ctx, repo, run.SHA, &run.Pipeline)
		}
	}
	admitted, err := write(a.Store, func(w *store.Writer) ([][2]string, error) { return AdmitWaiting(w, queueMax, orders, at) })
	if err != nil {
		slog.Error(fmt.Sprintf("CI: admitting waiting runs failed: %s", appError(err).Message))
		return
	}
	a.publishChecks(admitted)
}
