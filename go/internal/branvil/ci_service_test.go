package branvil

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/cifile"
	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/runner/ci"
)

// The CI service's own tests.

// ciService is an App with a CI queue of one attempt, whose configuration
// file is config.toml in its data directory, and repo_1 (acme/demo, not
// stored).
func ciServiceApp(t *testing.T) (*App, *Repo) {
	t.Helper()
	program, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	dir := t.TempDir()
	config := defaultConfigFile()
	config.CI = map[string]any{"queue_max": int64(1)}
	cfg := &Config{ConfigFile: config, DataDir: dir, File: filepath.Join(dir, "config.toml")}
	a := NewApp(cfg, "http://127.0.0.1:7878", openStore(t), &MemoryVault{}, program)
	repo := &Repo{ID: "repo_1", Path: "acme/demo", Workspace: "ws_1", DefaultBranch: "main", ProtectedBranches: []string{},
		RequiredApprovals: 1, ReviewRounds: 3, Labels: []string{}, Revision: 1}
	return a, repo
}

// runnerMembers inserts runner members named names.
func runnerMembers(t *testing.T, a *App, names ...string) {
	t.Helper()
	if err := a.Store.Write(func(w *store.Writer) error {
		for _, name := range names {
			if _, err := InsertMember(w, NewMember{Name: name, Kind: MemberRunner}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// testReport is a ready arm64 runner of this build with two slots.
func testReport() ci.RunnerReport {
	return ci.RunnerReport{Executor: "fixture", ExecutorState: ci.ExecutorReady, Architecture: "arm64",
		Images: []ci.Image{}, Version: base.BuildVersion(), MaxJobs: 2, Accept: true}
}

// age moves the runner's last report back by d.
func age(a *App, name string, d time.Duration) {
	a.ci.mu.Lock()
	defer a.ci.mu.Unlock()
	a.ci.runners[fold(name)].seen = a.ci.runners[fold(name)].seen.Add(-d)
}

func absentFor(a *App) time.Duration { return a.ci.absent() + time.Second }

// registerTest queues job test of sha on feature at createdAt.
func registerTest(t *testing.T, a *App, createdAt string) {
	t.Helper()
	if err := a.Store.Write(func(w *store.Writer) error {
		r := reg("sha", "feature", "test")
		r.Tree = nil
		_, err := Register(w, r, 10, createdAt)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func onlyAttempt(t *testing.T, a *App) Attempt {
	t.Helper()
	attempts := must[[]Attempt](t)(read(a.Store, func(r *store.Reader) ([]Attempt, error) { return AttemptsOf(r, "repo_1", "sha") }))
	return attempts[0]
}

// A runner's own job resources and its deletion take turns from the member
// check to the file: saved before the deletion they go with it, and after
// it they are refused, so a runner that joins again under the name starts
// from the Hub defaults.
func TestARunnersResourcesAndItsDeletionTakeTurns(t *testing.T) {
	t.Parallel()
	a, _ := ciServiceApp(t)
	limits := a.ci.settings.Limits()
	limits.MaxCPUs = 8
	for range 20 {
		runnerMembers(t, a, "old")
		var wg sync.WaitGroup
		var saved, deleted error
		wg.Go(func() { saved = a.SetRunnerLimits("old", limits) })
		wg.Go(func() { deleted = a.DeleteRunner("old") })
		wg.Wait()
		if deleted != nil {
			t.Fatal(deleted)
		}
		if saved != nil && errCode(saved) != "not_found" {
			t.Fatal(saved)
		}
		if _, source := a.ci.settings.RunnerLimits("old"); source != cifile.LimitsDefault {
			t.Errorf("saved=%v: the deleted runner keeps its resources", saved)
		}
		text, _ := os.ReadFile(a.Config.File)
		if strings.Contains(string(text), "old") {
			t.Errorf("saved=%v: %s", saved, text)
		}
	}
}

func TestRunnerDiagnosticsShowsCurrentMemberRunPreparation(t *testing.T) {
	t.Parallel()
	a, _ := ciServiceApp(t)
	const runner = "remote-runner"
	runnerMembers(t, a, runner)
	if err := a.SetRunnerMemberRuns(runner, true); err != nil {
		t.Fatal(err)
	}
	view := func() *ci.PreparationState {
		t.Helper()
		d := must[*RunnerDiagnostics](t)(a.RunnerDiagnostics([]string{}))
		i := slices.IndexFunc(d.Runners, func(r RunnerRow) bool { return r.Name == runner })
		return d.Runners[i].MemberRunPreparation
	}
	report := testReport()
	if got := view(); got != nil {
		t.Fatalf("before a report: %+v", got)
	}
	failed := ci.PreparationState{State: ci.PreparationFailed, Reason: ci.FailureSnapshot}
	for _, state := range []ci.PreparationState{{State: ci.PreparationPreparing}, failed,
		{State: ci.PreparationPreparing}, {State: ci.PreparationReady}} {
		report.MemberRuns = &ci.MemberInventory{Preparation: &state}
		a.ReportRunner(runner, "", report)
		if got := view(); got == nil || *got != state {
			t.Errorf("%+v: %+v", state, got)
		}
	}
	report.MemberRuns.Preparation = &failed
	a.ReportRunner(runner, "", report)
	if err := a.SetRunnerMemberRuns(runner, false); err != nil {
		t.Fatal(err)
	}
	if got := view(); got != nil {
		t.Errorf("member runs off: %+v", got)
	}
	if err := a.SetRunnerMemberRuns(runner, true); err != nil {
		t.Fatal(err)
	}
	a.ReportRunner(runner, "", report)
	if got := view(); got == nil || *got != failed {
		t.Errorf("on again: %+v", got)
	}
	age(a, runner, absentFor(a))
	if got := view(); got != nil {
		t.Errorf("offline: %+v", got)
	}
	report.Version = "another-build"
	a.ReportRunner(runner, "", report)
	if got := view(); got != nil {
		t.Errorf("another build: %+v", got)
	}
}

func TestRunnerLogsRecordOnlyConnectionAndVersionTransitions(t *testing.T) {
	t.Parallel()
	a, _ := ciServiceApp(t)
	var logged bytes.Buffer
	a.ci.log = slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{
		ReplaceAttr: func(groups []string, attr slog.Attr) slog.Attr {
			if attr.Key == slog.TimeKey || attr.Key == slog.LevelKey {
				return slog.Attr{}
			}
			return attr
		},
	}))
	ctx := t.Context()
	report := testReport()
	old := report
	old.Version = "older\nbuild"
	markStale := func(lastSeenAt string) {
		age(a, "runner-1", absentFor(a))
		a.ci.mu.Lock()
		a.ci.runners["runner-1"].lastSeenAt = lastSeenAt
		a.ci.mu.Unlock()
	}
	sweep := func() {
		t.Helper()
		if err := a.SweepCI(ctx); err != nil {
			t.Fatal(err)
		}
	}
	a.ReportRunner("runner-1", "Linux CI", old)
	a.ReportRunner("runner-1", "Linux CI", old)
	sweep()
	a.ReportRunner("runner-1", "Linux CI", report)
	busy := report
	busy.RunningJobs = 1
	a.ReportRunner("runner-1", "Linux CI", busy)
	markStale("2026-01-01T00:00:00.000Z")
	sweep()
	sweep()
	a.ReportRunner("runner-1", "Linux CI", report)
	// A report can arrive after the timeout but before the next sweep.
	markStale("2026-01-01T00:03:00.000Z")
	a.ReportRunner("runner-1", "", old)
	sweep()
	// A supervised stop before the timeout does not become a timeout later.
	a.runnerStopped("runner-1")
	markStale("2026-01-01T00:06:00.000Z")
	sweep()
	a.ReportRunner("runner-1", "", old)

	version := base.BuildVersion()
	if strings.ContainsAny(version, " =\"") {
		version = strconv.Quote(version)
	}
	oldVersion := `"older\nbuild"`
	want := strings.Join([]string{
		`msg="CI: runner connected" runner="Linux CI" runner_id=runner-1 version=` + oldVersion + ` version_matches=false`,
		`msg="CI: runner version changed" runner="Linux CI" runner_id=runner-1 previous_version=` + oldVersion + ` version=` + version + ` version_matches=true`,
		`msg="CI: runner disconnected" runner="Linux CI" runner_id=runner-1 last_seen_at=2026-01-01T00:00:00.000Z`,
		`msg="CI: runner connected" runner="Linux CI" runner_id=runner-1 version=` + version + ` version_matches=true`,
		`msg="CI: runner disconnected" runner="Linux CI" runner_id=runner-1 last_seen_at=2026-01-01T00:03:00.000Z`,
		`msg="CI: runner connected" runner=runner-1 runner_id=runner-1 version=` + oldVersion + ` version_matches=false`,
		`msg="CI: runner version changed" runner=runner-1 runner_id=runner-1 previous_version=` + version + ` version=` + oldVersion + ` version_matches=false`,
		`msg="CI: runner connected" runner=runner-1 runner_id=runner-1 version=` + oldVersion + ` version_matches=false`,
	}, "\n") + "\n"
	if got := logged.String(); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestExpiredRunnerReportsStayInTheListWithoutAffectingReadiness(t *testing.T) {
	t.Parallel()
	a, _ := ciServiceApp(t)
	runnerMembers(t, a, "expired", "ready", "silent")
	report := testReport()
	a.ReportRunner("expired", "", report)
	age(a, "expired", absentFor(a))
	view := must[*RunnerDiagnostics](t)(a.RunnerDiagnostics(nil))
	if view.State != "no_runner" || view.AbsentSecs != a.ci.config.RunnerAbsentSecs || view.StoppingUntil != nil {
		t.Errorf("%+v", view)
	}
	if r := view.Runners[0]; r.Name != "expired" || r.Connection != "offline" || r.LastSeenAt == nil {
		t.Errorf("%+v", r)
	}
	a.ReportRunner("ready", "", report)
	age(a, "ready", ramReportMaxAge+time.Second)
	alternatives := must[[]ClaimRunner](t)(read(a.Store, func(r *store.Reader) ([]ClaimRunner, error) {
		return a.onlineAlternatives(r, "another")
	}))
	if len(alternatives) != 1 || alternatives[0].Name != "ready" || alternatives[0].RAMFresh {
		t.Errorf("%+v", alternatives)
	}
	view = must[*RunnerDiagnostics](t)(a.RunnerDiagnostics(nil))
	var connections []string
	for _, r := range view.Runners {
		connections = append(connections, r.Connection)
	}
	if view.State != "ready" || !slices.Equal(connections, []string{"offline", "online", "never_seen"}) {
		t.Errorf("%s %v", view.State, connections)
	}
	limits, _ := a.ci.settings.RunnerLimits("ready")
	report.RunningJobs = uint64(limits.MaxJobs)
	a.ReportRunner("ready", "", report)
	alternatives = must[[]ClaimRunner](t)(read(a.Store, func(r *store.Reader) ([]ClaimRunner, error) {
		return a.onlineAlternatives(r, "another")
	}))
	if len(alternatives) != 1 || alternatives[0].HasFreeSlot {
		t.Errorf("busy: %+v", alternatives)
	}
}

func TestDisabledFailureNamesOnlyCapableRunnersAndWaitsForAnEnabledRunner(t *testing.T) {
	t.Parallel()
	for _, enabled := range []string{"unreported", "unreported_timed_out", "off_unreported", "old_build",
		"old_build_timed_out", "hub_not_registered", "offline", "busy", "wrong_image", "small_memory"} {
		t.Run(enabled, func(t *testing.T) {
			a, _ := ciServiceApp(t)
			if enabled == "unreported_timed_out" || enabled == "old_build_timed_out" {
				a.ci.started = time.Now().Add(-absentFor(a))
			}
			report := testReport()
			report.Images = []ci.Image{{Reference: "alpine", Architecture: "arm64", Digest: "sha256:test"}}
			runnerMembers(t, a, "off-a", "off-b", "off-other", "on")
			for _, name := range []string{"off-a", "off-b", "off-other"} {
				if err := a.SetRunnerCI(name, false); err != nil {
					t.Fatal(err)
				}
				if name == "off-other" {
					a.ReportRunner(name, "", testReport())
				} else {
					a.ReportRunner(name, "", report)
				}
			}
			on := report
			switch enabled {
			case "wrong_image":
				on.Images = nil
			case "old_build", "old_build_timed_out":
				on.Version = "old-build"
			case "small_memory", "busy":
				limits := a.ci.settings.Limits()

				if err := a.SetRunnerLimits("on", limits); err != nil {
					t.Fatal(err)
				}
				on.Machine = &ci.Machine{LogicalCPUs: 8, TotalMemoryMiB: 8192}

				if enabled == "small_memory" {
					on.Machine.TotalMemoryMiB = 512
				}
			}
			if enabled == "off_unreported" || enabled == "hub_not_registered" {
				if err := a.SetRunnerCI("on", false); err != nil {
					t.Fatal(err)
				}
			}
			if enabled == "hub_not_registered" {
				if err := a.ci.settings.SetCIEnabled(HubRunnerName, true); err != nil {
					t.Fatal(err)
				}
			}
			if !slices.Contains([]string{"unreported", "unreported_timed_out", "off_unreported", "hub_not_registered"}, enabled) {
				a.ReportRunner("on", "", on)
			}
			if enabled == "offline" {
				a.runnerStopped("on")
			}
			registerTest(t, a, now())
			if err := a.SweepCI(t.Context()); err != nil {
				t.Fatal(err)
			}
			attempt := onlyAttempt(t, a)
			if slices.Contains([]string{"unreported", "old_build", "hub_not_registered", "offline", "busy"}, enabled) {
				if attempt.Status != "queued" {
					t.Errorf("%+v", attempt)
				}
				return
			}
			if attempt.Conclusion == nil || *attempt.Conclusion != "startup_failure" ||
				!slices.Equal(attempt.CIDisabledRunners, []string{"off-a", "off-b"}) {
				t.Errorf("%+v", attempt)
			}
		})
	}
}

func TestMissingImagesExpireEvenWhileAnIncompatibleRunnerIsOnline(t *testing.T) {
	t.Parallel()
	for _, c := range []string{"missing", "ready", "unavailable", "sync"} {
		t.Run(c, func(t *testing.T) {
			a, _ := ciServiceApp(t)
			a.ci.started = time.Now().Add(-121 * time.Second)
			registerTest(t, a, "2026-01-01T00:00:00Z")
			report := ci.RunnerReport{Executor: "test", ExecutorState: ci.ExecutorReady, Architecture: "amd64",
				Images:  []ci.Image{{Reference: "other", Architecture: "amd64", Digest: "sha256:test"}},
				Version: base.BuildVersion(), MaxJobs: 1, Accept: true}
			switch c {
			case "ready":
				report.Images[0].Reference = "alpine"
			case "unavailable":
				report.ExecutorState, report.ExecutorDetail = ci.ExecutorUnavailable, ptr("msb was not found")
			case "sync":
				report.ExecutorDetail = ptr("image synchronization failed: disk full")
			}
			a.ReportRunner("r", "", report)
			if err := a.SweepCI(t.Context()); err != nil {
				t.Fatal(err)
			}
			attempt := onlyAttempt(t, a)
			if c == "ready" {
				if attempt.Status != "queued" {
					t.Errorf("%+v", attempt)
				}
				return
			}
			if attempt.Conclusion == nil || *attempt.Conclusion != "startup_failure" || attempt.Details == nil {
				t.Fatalf("%+v", attempt)
			}
			details := *attempt.Details
			for _, part := range []string{"alpine", "amd64", "Settings → Agent execution environment", "runner pull",
				map[string]string{"unavailable": "msb was not found", "sync": "disk full"}[c]} {
				if !strings.Contains(details, part) {
					t.Errorf("%q lacks %q", details, part)
				}
			}
		})
	}
}

// checkNames are the names of checks in order.
func checkNames(checks []CICheck) []string {
	names := []string{}
	for _, c := range checks {
		names = append(names, c.Name)
	}
	return names
}

func TestTimedExternalChecksPrecedeClaimsAndUnadmittedChecksComeLast(t *testing.T) {
	t.Parallel()
	a, repo := ciServiceApp(t)
	if err := a.Store.Write(func(w *store.Writer) error {
		r := reg("sha", "feature", "a", "m", "z")
		r.Order, r.Tree = []string{"z", "a", "m"}, nil
		if _, err := Register(w, r, 10, "2026-11-14T00:00:00Z"); err != nil {
			return err
		}
		_, err := claim(w, "runner", 60, "2026-11-14T00:00:01Z")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	checks := must[CIChecks](t)(a.HeadChecks(t.Context(), repo, "sha")).Checks
	checks = append(checks, CICheck{Name: "older-host-check", Status: "completed", StartedAt: ptr("2026-11-14T00:00:00Z")},
		CICheck{Name: "not-admitted", Status: "queued"})
	if err := a.OrderChecks(checks); err != nil {
		t.Fatal(err)
	}
	if got := checkNames(checks); !slices.Equal(got, []string{"older-host-check", "z", "a", "m", "not-admitted"}) {
		t.Error(got)
	}
}

func TestWaitingAndQueuedChecksExplainCurrentDeferral(t *testing.T) {
	t.Parallel()
	a, repo := ciServiceApp(t)
	if err := a.Store.Write(func(w *store.Writer) error {
		for _, sha := range []string{"queued", "waiting"} {
			r := reg(sha, "feature", "test")
			r.Tree = nil
			if _, err := Register(w, r, 1, "2026-10-27T00:00:00Z"); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for sha, want := range map[string]string{
		"queued":  "Deferred: no repository record. It runs when no other job is queued.",
		"waiting": "Waiting for room in the CI queue (1 attempts at most). Deferred: no repository record.",
	} {
		checks := must[CIChecks](t)(a.HeadChecks(t.Context(), repo, sha)).Checks
		if d := checks[0].Details; d == nil || *d != want {
			t.Errorf("%s: %v", sha, d)
		}
	}
}

func TestAReselectedSkipIsPendingWhileWaitingAndNeverAProtectedFailure(t *testing.T) {
	t.Parallel()
	a, repo := ciServiceApp(t)
	if err := a.Store.Write(func(w *store.Writer) error {
		if err := w.Put(store.Repos, idKey(repo.ID), repo); err != nil {
			return err
		}
		head := reg("head", "feature", "test")
		head.Selection = &JobSelection{PostMergeJobs: []string{}, Bases: []SelectionBase{}, SkippedJobs: []string{"test"}}
		if _, err := Register(w, head, 1, "2026-10-27T00:00:00Z"); err != nil {
			return err
		}
		// Fill the active-class budget; deferred work no longer blocks main.
		if _, err := Register(w, reg("busy", "main", "test"), 1, "2026-10-27T00:00:00Z"); err != nil {
			return err
		}
		if _, err := Register(w, reg("head", "main", "test"), 1, "2026-10-27T00:00:01Z"); err != nil {
			return err
		}
		run, err := GetRun(&w.Reader, repo.ID, "head")
		if err == nil && !run.Waiting {
			t.Error("head does not wait")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	c := must[CIChecks](t)(a.HeadChecks(t.Context(), repo, "head")).Checks[0]
	if c.Status != "queued" || c.PathSkip != nil || c.HeadSatisfied() {
		t.Errorf("%+v", c)
	}
}

func TestARequiredJobSkippedAsPostMergeWaitsForTheCurrentBase(t *testing.T) {
	t.Parallel()
	a, repo := ciServiceApp(t)
	skipped := func(name string, reason SkipReason) CICheck {
		return CICheck{Name: name, Status: "completed", Conclusion: ptr("skipped"),
			PathSkip: &PathSkip{Reason: reason, Paths: []string{}, Bases: []SelectionBase{}}}
	}
	report := CIChecks{RunRegistered: true, ChecksExpected: true, Checks: []CICheck{
		skipped("e2e", SkipPostMerge), skipped("lint", SkipPaths), skipped("release", SkipPostMerge)}}
	if err := a.Require(t.Context(), repo, "head", &report, &PullRequired{Names: []string{"e2e", "lint"}}); err != nil {
		t.Fatal(err)
	}
	e2e, lint, release := report.Checks[0], report.Checks[1], report.Checks[2]
	if len(report.Checks) != 3 || e2e.Status != "queued" || e2e.Conclusion != nil || e2e.HeadSatisfied() {
		t.Errorf("%+v", report.Checks)
	}
	if !lint.HeadSatisfied() || !release.HeadSatisfied() {
		t.Errorf("%+v %+v", lint, release)
	}
}

// workTree is a non-bare repository of the test, committed to by Fixture.
type workTree struct {
	t   *testing.T
	a   *App
	dir string
}

func newWorkTree(t *testing.T, a *App, branch string) *workTree {
	w := &workTree{t, a, filepath.Join(t.TempDir(), "work")}
	w.git(nil, "init", "-q", "-b", branch, w.dir)
	return w
}

func (w *workTree) git(env []string, args ...string) string {
	w.t.Helper()
	out, err := w.a.git.runInput(w.t.Context(), "", env, strings.NewReader(""), args...)
	if err != nil || !out.ok() {
		w.t.Fatalf("git %v: %v %s", args, err, out.Stderr)
	}
	return strings.TrimSpace(out.text())
}

func (w *workTree) write(path, content string) {
	w.t.Helper()
	path = filepath.Join(w.dir, path)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		w.t.Fatal(err)
	}
}

// commit commits everything and gives the commit.
func (w *workTree) commit(message string) string {
	w.git(nil, "-C", w.dir, "add", "-A")
	w.git([]string{"GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid",
		"GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid"},
		"-C", w.dir, "commit", "--allow-empty", "-qm", message)
	return w.git(nil, "-C", w.dir, "rev-parse", "HEAD")
}

// push pushes refspecs to repo's bare repository.
func (w *workTree) push(repo *Repo, refspecs ...string) {
	w.git(nil, append([]string{"-C", w.dir, "push", "-q", w.a.Layout.RepoDir(repo.Path)}, refspecs...)...)
}

// storedBare stores repo, with an open pull request from feature into main
// when pull, and creates its bare repository.
func storedBare(t *testing.T, a *App, repo *Repo, pull bool) {
	t.Helper()
	if err := a.Layout.Create(); err != nil {
		t.Fatal(err)
	}
	if err := a.Store.Write(func(w *store.Writer) error {
		if err := w.Put(store.Repos, idKey(repo.ID), repo); err != nil || !pull {
			return err
		}
		return writePull(w, nil, &Pull{Repo: repo.ID, Number: 1, Title: "Gate ownership", State: "open", Author: "member1",
			Head: "feature", Base: "main", Reviewers: []string{}, Tickets: []TicketLink{}, Labels: []string{},
			ReviewedBy: []string{}, CreatedAt: now(), UpdatedAt: now(), Revision: 1})
	}); err != nil {
		t.Fatal(err)
	}
	if err := a.git.initBare(t.Context(), a.Layout.RepoDir(repo.Path), "main"); err != nil {
		t.Fatal(err)
	}
}

// rawDigest is the input digest by its definition, independently of
// JobInputs.
func rawDigest(t *testing.T, a *App, repo *Repo, sha string, paths ...string) string {
	t.Helper()
	args := []string{"diff-tree", "-r", "-z", "--no-renames", "--raw", "4b825dc642cb6eb9a060e54bf8d69288fbee4904", sha, "--"}
	for _, p := range paths {
		args = append(args, ":(glob)"+p)
	}
	out, err := a.git.run(t.Context(), a.Layout.RepoDir(repo.Path), args...)
	if err != nil || !out.ok() || len(out.Stdout) == 0 {
		t.Fatalf("%v %s", err, out.Stderr)
	}
	sum := sha256.Sum256(out.Stdout)
	return hex.EncodeToString(sum[:])
}

func TestRegistrationsRecordTheInputsOfTheJobsWithPaths(t *testing.T) {
	t.Parallel()
	a, repo := ciServiceApp(t)
	ctx := t.Context()
	storedBare(t, a, repo, true)
	work := newWorkTree(t, a, "main")
	work.write(PipelinePath, inputsPipeline("'src/**'"))
	work.write("src/a.txt", "a")
	work.write("src/b.txt", "b")
	main := work.commit("main")
	work.write("src/a.txt", "changed")
	head := work.commit("head")
	work.push(repo, main+":refs/heads/main", head+":refs/heads/feature")
	run := func(sha string) *Run {
		t.Helper()
		return must[*Run](t)(read(a.Store, func(r *store.Reader) (*Run, error) { return GetRun(r, repo.ID, sha) }))
	}
	reconcile := func(want int) {
		t.Helper()
		if got := must[int](t)(a.ReconcileCI(ctx)); got != want {
			t.Errorf("reconciled %d, want %d", got, want)
		}
	}
	lint := func(digest string) map[string]string { return map[string]string{"lint": digest} }
	reconcile(2)
	mainInputs := lint(rawDigest(t, a, repo, main, "src/**"))
	if got := run(main).Inputs; !maps.Equal(got, mainInputs) {
		t.Errorf("main: %v, want %v", got, mainInputs)
	}
	expected := lint(rawDigest(t, a, repo, head, "src/**"))
	if got := run(head).Inputs; !maps.Equal(got, expected) || maps.Equal(lint(rawDigest(t, a, repo, main, "src/**")), expected) {
		t.Errorf("%v %v", got, expected)
	}
	// An upgraded run has none until the reconciler registers it again; a
	// run read with other paths gets the digest of the commit's own.
	for _, stale := range []map[string]string{{}, lint("stale")} {
		old := run(head)
		old.Inputs = stale
		if len(stale) > 0 {
			old.Pipeline.Jobs[0].Paths = []string{"other/**"}
		}
		if err := a.Store.Write(func(w *store.Writer) error { return PutRun(w, old) }); err != nil {
			t.Fatal(err)
		}
		reconcile(1)
		if got := run(head).Inputs; !maps.Equal(got, expected) {
			t.Errorf("%v: %v", stale, got)
		}
	}
	// A commit that changes the job's paths has the digest of its paths.
	work.write(PipelinePath, inputsPipeline("'src/a.txt'"))
	next := work.commit("narrower paths")
	work.push(repo, next+":refs/heads/feature")
	reconcile(1)
	narrow := rawDigest(t, a, repo, next, "src/a.txt")
	if narrow == rawDigest(t, a, repo, next, "src/**") || !maps.Equal(run(next).Inputs, lint(narrow)) {
		t.Errorf("%v %s", run(next).Inputs, narrow)
	}
}

func TestHiddenGateRefsReconcileExactCurrentGatesAndSupersedeOnMoveOrDelete(t *testing.T) {
	t.Parallel()
	a, repo := ciServiceApp(t)
	// Even an explicit protection pattern cannot make a hidden gate save
	// caches.
	repo.ProtectedBranches = []string{"gate/7"}
	storedBare(t, a, repo, false)
	work := newWorkTree(t, a, "feature")
	work.write(PipelinePath, "[[jobs]]\nname = 'test'\nimage = 'alpine'\ncommands = ['true']\n")
	first := work.commit("first")
	second := work.commit("second")
	work.push(repo, "HEAD:refs/heads/staging")
	dir := a.Layout.RepoDir(repo.Path)
	for _, args := range [][]string{{"update-ref", "refs/branvil/gate/7", first, zeroSHA},
		{"update-ref", "-d", "refs/heads/staging", second}} {
		if _, err := a.git.runOK(t.Context(), dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	if got := must[int](t)(a.ReconcileCI(t.Context())); got != 0 {
		t.Errorf("an unowned hidden ref is CI: %d", got)
	}
	if run := must[*Run](t)(read(a.Store, func(r *store.Reader) (*Run, error) { return GetRun(r, repo.ID, first) })); run != nil {
		t.Errorf("%+v", run)
	}
}

func TestACommitWithoutARunIsPendingNeverNoChecks(t *testing.T) {
	t.Parallel()
	a, repo := ciServiceApp(t)
	// A commit Git cannot read (there is no repository here) is still
	// expected, never "no checks".
	c := must[CIChecks](t)(a.HeadChecks(t.Context(), repo, "s1"))
	if !c.ChecksExpected || len(c.Checks) != 0 {
		t.Fatalf("%+v", c)
	}
	if err := a.Require(t.Context(), repo, "s1", &c, &PullRequired{Names: []string{"test"}}); err != nil {
		t.Fatal(err)
	}
	if len(c.Checks) != 1 || c.Checks[0].Status != "queued" || c.Checks[0].Recorded() || c.Checks[0].Succeeded() ||
		!strings.Contains(*c.Checks[0].Details, "No CI run") {
		t.Errorf("%+v", c.Checks)
	}
}

func TestARunTakesItsCommitsPipelineAndCountsOnlyItsJobs(t *testing.T) {
	t.Parallel()
	a, repo := ciServiceApp(t)
	ctx := t.Context()
	register := func(jobs ...ci.JobDef) bool {
		t.Helper()
		r := reg("s1", "feature")
		r.Pipeline.Jobs = jobs
		return must[bool](t)(write(a.Store, func(w *store.Writer) (bool, error) { return Register(w, r, 10, now()) }))
	}
	test := func(c CIChecks) *CICheck {
		i := slices.IndexFunc(c.Checks, func(x CICheck) bool { return x.Name == "test" })
		if i < 0 {
			return nil
		}
		return &c.Checks[i]
	}
	// Recorded with another pipeline (a base's), and its test succeeded.
	if !register(ciJob("test")) {
		t.Fatal("not registered")
	}
	if err := a.Store.Write(func(w *store.Writer) error {
		c, err := claim(w, "r", 60, now())
		if err == nil {
			_, err = finish(w, c, "success", ci.ResultInfo{}, now())
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if c := test(must[CIChecks](t)(a.HeadChecks(ctx, repo, "s1"))); c == nil || !c.Succeeded() {
		t.Fatalf("%+v", c)
	}
	// The commit's own pipeline has no test: the old success is not a check.
	if !register(ciJob("lint")) {
		t.Fatal("not registered")
	}
	c := must[CIChecks](t)(a.HeadChecks(ctx, repo, "s1"))
	if test(c) != nil {
		t.Fatalf("%+v", c)
	}
	if err := a.Require(ctx, repo, "s1", &c, &PullRequired{Names: []string{"test"}}); err != nil {
		t.Fatal(err)
	}
	if x := test(c); x.Conclusion == nil || *x.Conclusion != "failure" || x.Recorded() {
		t.Errorf("%+v", x)
	}
	if !slices.ContainsFunc(c.Checks, func(x CICheck) bool { return x.Name == "lint" && x.Recorded() }) {
		t.Errorf("%+v", c.Checks)
	}
	// Its test is another definition: it runs again, and only that counts.
	changed := ciJob("test")
	changed.Commands = []string{"echo changed"}
	if !register(changed, ciJob("lint")) {
		t.Fatal("not registered")
	}
	if x := test(must[CIChecks](t)(a.HeadChecks(ctx, repo, "s1"))); x.Status != "queued" || x.Attempt == nil || *x.Attempt != 2 {
		t.Errorf("%+v", x)
	}
	// The same pipeline again changes nothing.
	if register(changed, ciJob("lint")) {
		t.Error("the same pipeline changed the run")
	}
}

func TestWaitingRunsAndMissingJobsShowWhy(t *testing.T) {
	t.Parallel()
	a, repo := ciServiceApp(t)
	ctx, at := t.Context(), now()
	if err := a.Store.Write(func(w *store.Writer) error {
		if _, err := Register(w, reg("s1", "feature", "lint"), 1, at); err != nil {
			return err
		}
		_, err := Register(w, reg("s2", "feature", "test"), 1, at)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// s1 took the only slot: s2's job waits, visibly.
	c := must[CIChecks](t)(a.HeadChecks(ctx, repo, "s2"))
	if len(c.Checks) != 1 || c.Checks[0].Status != "queued" || !strings.Contains(*c.Checks[0].Details, "Waiting for room") {
		t.Errorf("%+v", c.Checks)
	}
	// s1's pipeline has no job named like the required check.
	c = must[CIChecks](t)(a.HeadChecks(ctx, repo, "s1"))
	if err := a.Require(ctx, repo, "s1", &c, &PullRequired{Names: []string{"test"}}); err != nil {
		t.Fatal(err)
	}
	for _, x := range c.Checks {
		switch x.Name {
		case "test":
			if *x.Conclusion != "failure" || !strings.Contains(*x.Details, "defines no job named test") {
				t.Errorf("%+v", x)
			}
		case "lint":
			if !x.Recorded() || *x.DetailsURL != "http://127.0.0.1:7878/workspaces/acme/repos/demo/jobs/"+*x.AttemptID {
				t.Errorf("%+v", x)
			}
		}
	}
}

func TestVerificationReconcileIsolatesUnreadableAndArchivedRepositories(t *testing.T) {
	t.Parallel()
	a, repo := ciServiceApp(t)
	storedBare(t, a, repo, false)
	work := newWorkTree(t, a, "main")
	work.write(PipelinePath, inputsPipeline("'src/**'"))
	work.write("src/one", "source")
	sha := work.commit("main")
	work.push(repo, sha+":refs/heads/main")
	other := *repo
	other.ID, other.Path = "a-missing", "acme/a-missing"
	archived := *repo
	archived.ID, archived.Path, archived.Archived = "repo_archived", "acme/archived", true
	storedBare(t, a, &archived, false)
	work.push(&archived, sha+":refs/heads/main")
	if err := a.Store.Write(func(w *store.Writer) error { return w.Put(store.Repos, idKey(other.ID), &other) }); err != nil {
		t.Fatal(err)
	}
	if got := must[int](t)(a.ReconcileCI(t.Context())); got != 1 {
		t.Fatalf("reconciled %d repositories", got)
	}
	stale := archived
	stale.Archived = false
	must[int](t)(a.advanceVerification(t.Context(), &stale, true))
	if err := a.Store.Read(func(r *store.Reader) error {
		ok, err := verifyRunning(r, repo.ID, sha)
		if err != nil || !ok {
			t.Fatalf("healthy repository skipped verification: %v %v", ok, err)
		}
		if run, err := GetRun(r, archived.ID, sha); err != nil || run != nil {
			t.Fatalf("archived repository registered a run: %v %v", run, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestVerificationPromotionReplacesFailedHeadAttemptsAndKeepsSuccesses(t *testing.T) {
	t.Parallel()
	for _, conclusion := range []string{"failure", "cancelled", "timed_out", "startup_failure"} {
		t.Run(conclusion, func(t *testing.T) {
			a, repo := ciServiceApp(t)
			storedBare(t, a, repo, false)
			work := newWorkTree(t, a, "main")
			work.write(PipelinePath, "[[jobs]]\nname='lint'\nimage='alpine'\ncommands=['true']\n"+
				"[[jobs]]\nname='test'\nimage='alpine'\ncommands=['true']\n")
			sha := work.commit("pipeline")
			work.push(repo, sha+":refs/heads/main", sha+":refs/heads/feature")
			ctx := t.Context()
			reg := must[Registration](t)(a.registration(ctx, repo, "feature", sha))
			registerIn(t, a.Store, reg, 10, ciT0)
			failed := finishIn(t, a.Store, claimIn(t, a.Store, ciT0), conclusion, ciT0)
			success := finishIn(t, a.Store, claimIn(t, a.Store, ciT0), "success", ciT0)
			must[int](t)(a.advanceVerification(ctx, repo, false))
			reg = must[Registration](t)(a.registration(ctx, repo, repo.DefaultBranch, sha))
			current := latestIn(t, a.Store, sha)
			if len(current) != 2 || !slices.ContainsFunc(current, func(at Attempt) bool {
				return at.Job.Name == failed.Job.Name && at.Status == "queued" && at.Number == 2
			}) || !slices.ContainsFunc(current, func(at Attempt) bool { return at.ID == success.ID && at.concluded("success") }) {
				t.Fatalf("main promotion: %+v", current)
			}
			if registerIn(t, a.Store, reg, 10, ciT1) || len(attemptsIn(t, a.Store, sha)) != 3 {
				t.Fatal("repeat registration created more attempts")
			}
			finishIn(t, a.Store, claimIn(t, a.Store, ciT1), "success", ciT1)
			must[int](t)(a.advanceVerification(ctx, repo, false))
			v := must[*verification](t)(read(a.Store, func(r *store.Reader) (*verification, error) { return verificationOf(r, repo.ID, "") }))
			if v.State != "passed" || v.LastVerified == nil || v.LastVerified.SHA != sha {
				t.Fatalf("main verification: %+v", v)
			}
		})
	}
}

func TestPathsReuseBecomesPendingWhileProtectedWorkWaits(t *testing.T) {
	t.Parallel()
	a, repo := ciServiceApp(t)
	initial := func(sha, branch string) Registration {
		r := reuseHead(sha, branch, "d1")
		r.Repo, r.RepoPath = repo.ID, repo.Path
		return r
	}
	if err := a.Store.Write(func(w *store.Writer) error {
		if err := w.Put(store.Repos, idKey(repo.ID), repo); err != nil {
			return err
		}
		source := endReuse(t, w, offerReuse(t, w, initial("source", "feature"), ciT0), "success", nil, ciT0)
		claim := offerReuse(t, w, initial("head", "feature"), ciT0)
		endReuse(t, w, claim, "success", &source.ID, ciT0)
		must[bool](t)(Register(w, initial("busy", "main"), 1, ciT0))
		must[bool](t)(Register(w, initial("head", "main"), 1, ciT0))
		run := must[*Run](t)(GetRun(&w.Reader, repo.ID, "head"))
		if run == nil || !run.Waiting {
			t.Fatalf("protected run did not wait: %+v", run)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	report := must[CIChecks](t)(a.HeadChecks(t.Context(), repo, "head"))
	if len(report.Checks) != 1 || report.Checks[0].Status != "queued" || report.Checks[0].ReusedFrom != nil {
		t.Fatalf("old paths reuse remained current: %+v", report)
	}
}

// returningMac is a host that is asked which machines are registered just
// when the Mac's report arrives.
type returningMac struct {
	ownerHost
	returns func()
}

func (h *returningMac) MachineRunners() map[string]string {
	h.returns()
	return nil
}

// A Mac that comes back in the middle of a sweep is back for all of the
// sweep's decisions or for none: the jobs that waited for it do not fail.
func TestAMacThatReturnsDuringASweepKeepsItsJobsWaiting(t *testing.T) {
	t.Parallel()
	for _, otherOff := range []bool{false, true} {
		a, _ := ciServiceApp(t)
		a.ci.started = a.ci.started.Add(-absentFor(a))
		runnerMembers(t, a, "macbook", "idle-mac")
		ready := testReport()
		image := heldImage()
		image.OS = ci.MacOS
		ready.Images = []ci.Image{image}
		if err := a.keepNativeImages("macbook", &ready); err != nil {
			t.Fatal(err)
		}
		if otherOff {
			if err := a.ci.settings.SetCIEnabled("idle-mac", false); err != nil {
				t.Fatal(err)
			}
			a.ReportRunner("idle-mac", "", ready)
		}
		a.SetHost(&returningMac{returns: func() { a.ReportRunner("macbook", "", ready) }})
		if err := a.Store.Write(func(w *store.Writer) error {
			putCIRepo(t, w, 0)
			r := reg("sha", "feature", "one", "two")
			for i := range r.Pipeline.Jobs {
				r.Pipeline.Jobs[i].OS = ci.MacOS
			}
			_, err := Register(w, r, 10, ciT0)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := a.SweepCI(t.Context()); err != nil {
			t.Fatal(err)
		}
		for _, x := range must[[]Attempt](t)(read(a.Store, func(r *store.Reader) ([]Attempt, error) {
			return store.PrefixAll[Attempt](r, store.CIAttempts, nil)
		})) {
			if x.Status != "queued" {
				t.Errorf("another Mac off %v: %s %s: %v", otherOff, x.Job.Name, x.Status, x.DisplayDetails())
			}
		}
	}
}
