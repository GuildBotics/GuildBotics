package branvil_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/runner"
	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/runner/executor"
	"guildbotics/go/internal/runner/executor/executortest"
	"guildbotics/go/internal/runner/native"
	"guildbotics/go/internal/runner/workspace"
)

// The real runner loop against the service's runner API, with the fake
// executor. Its pipeline is at the head of pull request !1.

// runnerWorld is a world whose runner member runner1 runs runner with the
// pipeline at head.
type runnerWorld struct {
	*branviltest.World
	head   string
	runner *runner.Runner
}

// newRunnerWorld opens pull request !1 of the branch ci with pipeline and
// readies runner1's runner, whose requests go through transport (nil for
// a plain one), with attempt leases of lease seconds.
func newRunnerWorld(t *testing.T, pipeline string, lease int, transport http.RoundTripper) *runnerWorld {
	t.Helper()
	w := branviltest.NewWorld(t, func(data string) {
		branviltest.SetCIConfig(t, data, map[string]any{"lease_secs": lease})
	})
	token := w.Member(w.Owner, "runner1", "runner")
	head := w.PushChange("ci", ".guildbotics-ci.toml", pipeline)
	w.OpenPull("ci", []any{})
	r := runner.NewRunner(runner.NewAPI(w.URL, token, transport), filepath.Join(w.Dir, "runner"), branviltest.GitPath(t))
	r.IdleWait = 50 * time.Millisecond
	r.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	return &runnerWorld{w, head, r}
}

// check is the check name of head.
func (w *runnerWorld) check(name string) branviltest.J {
	w.T.Helper()
	for _, c := range w.CommitChecks(w.head).Items("checks") {
		if c.S("name") == name {
			return c
		}
	}
	return branviltest.J{}
}

// log is attempt id's log.
func (w *runnerWorld) log(id string) string {
	w.T.Helper()
	return w.OK(fmt.Sprintf("%s/jobs/%s/log?tail_bytes=1048576", w.RepoPath(), id), w.Mira).S("log")
}

// limit changes runner1's limits as the owner.
func (w *runnerWorld) limit(change map[string]any) {
	w.T.Helper()
	limits, _ := branviltest.RunnerRow(w.T, w.CISettings(), "runner1").At("limits").V.(map[string]any)
	for k, v := range change {
		limits[k] = v
	}
	w.Want(http.StatusOK, "PUT", "/admin/ci/runners/runner1/limits", w.Owner, limits)
}

// revoke revokes every token of runner1.
func (w *runnerWorld) revoke() {
	w.T.Helper()
	for _, token := range w.OK("/members/runner1/tokens", w.Owner).Items("items") {
		w.Want(http.StatusNoContent, "DELETE", "/members/runner1/tokens/"+token.S("id"), w.Owner, nil)
	}
}

// once runs one attempt, if there is one.
func (w *runnerWorld) once(e executor.Executor) bool {
	w.T.Helper()
	ran, err := w.runner.Once(w.T.Context(), e)
	if err != nil {
		w.T.Fatal(err)
	}
	return ran
}

// serve serves e until the test ends; the channel gets what it returned.
func (w *runnerWorld) serve(e executor.Executor) <-chan error {
	ctx, stop := context.WithCancel(context.Background())
	result, done := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(done)
		result <- w.runner.Serve(ctx, e)
	}()
	w.T.Cleanup(func() {
		stop()
		<-done
	})
	return result
}

// ended is what serving returned, once it has.
func ended(t *testing.T, served <-chan error) error {
	t.Helper()
	var err error
	branviltest.Eventually(t, "the runner stops", func() bool {
		select {
		case err = <-served:
			return true
		default:
			return false
		}
	})
	return err
}

// roundTrip is a transport made of a function.
type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestSynchronizationDoesNotBlockCachedJobsOrRunnerReports(t *testing.T) {
	t.Parallel()
	for _, blocked := range []bool{false, true} {
		w := newRunnerWorld(t, "[[jobs]]\nname = 'test'\nimage = 'alpine'\ncommands = ['echo ok']\n", 3, nil)
		w.runner.SyncImages = func(ctx context.Context) error {
			if blocked {
				<-ctx.Done()
				return ctx.Err()
			}
			return errors.New("broken archive")
		}
		served := w.serve(executortest.NewFake())
		branviltest.Eventually(t, "the cached job succeeded", func() bool { return w.check("test").S("conclusion") == "success" })
		detail := map[bool]string{true: "synchronization in progress", false: "broken archive"}[blocked]
		branviltest.Eventually(t, detail, func() bool { return strings.Contains(w.Diagnostics().String(), detail) })
		w.revoke()
		if err := ended(t, served); err == nil {
			t.Errorf("blocked %v: the runner served on", blocked)
		}
	}
}

// A job whose image no runner has says how to register it, with the
// diagnostics of its own OS alone.
func TestAJobWithoutItsImageExplainsItsOwnOS(t *testing.T) {
	t.Parallel()
	systems := []string{"linux", "windows", "macos"}
	for host, said := range map[string]string{"windows": "No Windows CI image is registered", "macos": "macOS CI jobs cannot run"} {
		t.Run(host, func(t *testing.T) {
			t.Parallel()
			world := branviltest.NewWorld(t, func(data string) {
				branviltest.SetCIConfig(t, data, map[string]any{"runner_absent_secs": 2})
			})
			token := world.Member(world.Owner, "runner1", "runner")
			head := world.PushChange("ci", ".guildbotics-ci.toml",
				"[[jobs]]\nname = 'linux'\nimage = 'absent'\ncommands = ['echo ok']\n\n"+nativeJob("windows", "absent")+nativeJob("macos", "absent"))
			world.OnTestClock(t, func(t *testing.T, world *branviltest.World) {
				world.OpenPull("ci", []any{})
				w := &runnerWorld{world, head, runner.NewRunner(runner.NewAPI(world.URL, token, world.Transport()), filepath.Join(world.Dir, "runner"), branviltest.GitPath(t))}
				home := t.TempDir()
				both := runner.WithNative(executortest.NewFake(), emptyNative(host, home))
				branviltest.Every(t, time.Second, "the jobs fail to start", func() bool {
					w.once(both)
					return !slices.ContainsFunc(systems, func(os string) bool { return w.check(os).S("conclusion") != "startup_failure" })
				})
				for _, os := range systems {
					check := w.check(os)
					notices := w.Job(check.S("attempt_id")).Items("notices")
					if len(notices) < 2 || len(check.Items("notices")) != len(notices) {
						t.Errorf("%s: notices of the check %v, of the job %v", os, check, notices)
						continue
					}
					if register := notices[len(notices)-2]; register.S("key") != "register_"+os+"_image" || register.S("params", "image") != "absent" {
						t.Errorf("%s: %v", os, register)
					}
					for _, native := range []string{said, home} {
						if strings.Contains(check.S("details"), native) != (os == host) {
							t.Errorf("%s: %q in %s", os, native, check.S("details"))
						}
					}
				}
			})
		})
	}
}

// nativeJob is a job of the pipeline named after its os.
func nativeJob(os, image string) string {
	return fmt.Sprintf("[[jobs]]\nname = '%s'\nos = '%[1]s'\nimage = '%s'\ncommands = ['echo ok']\n\n", os, image)
}

// emptyNative runs the jobs of os, with no image registered in home.
func emptyNative(os, home string) native.Executor {
	if os == ci.Windows {
		return &native.HyperV{Home: home, Language: "en"}
	}
	return native.New(native.Options{Home: home, Language: "en", Privileged: func(string) bool { return false }})
}

// lostImage is an executor whose image went after the runner reported it.
type lostImage struct{ *executortest.Fake }

func (lostImage) ResolveImage(context.Context, *ci.JobDef, chan<- []byte) (string, *executor.ImageLock, error) {
	return "", nil, executor.ImageMissing("")
}

// reportedNative is an executor that reported an alpine it cannot resolve.
type reportedNative struct{ native.Executor }

func (n reportedNative) Inventory() executor.Inventory {
	return executor.Inventory{Images: []ci.Image{{Reference: "alpine", OS: n.OS(), Architecture: ci.Architecture(), Digest: executortest.DigestOf("alpine")}}}
}

// brokenRuntime is a Hyper-V that does not answer.
type brokenRuntime struct{ native.Containers }

func (brokenRuntime) Check(string) error { return errors.New("HCS unavailable") }

func TestAnImageThatWentAfterTheClaimSaysHowToRegisterIt(t *testing.T) {
	t.Parallel()
	for _, os := range []string{"linux", "windows", "macos"} {
		t.Run(os, func(t *testing.T) {
			t.Parallel()
			pipeline, home := "[[jobs]]\nname = 'linux'\nimage = 'alpine'\ncommands = ['echo ok']\n", t.TempDir()
			want := []string{"claimed_image_missing", "register_linux_image", "retry_job"}
			var e executor.Executor = lostImage{executortest.NewFake()}
			if os != "linux" {
				pipeline = nativeJob(os, "alpine")
				want = []string{"claimed_image_missing", "runner_diagnostic", "register_" + os + "_image", "retry_job"}
				e = runner.WithNative(executortest.NewFake(), reportedNative{emptyNative(os, home)})
			}
			w := newRunnerWorld(t, pipeline, 3, nil)
			if !w.once(e) {
				t.Fatal("nothing claimed")
			}
			check := w.check(os)
			var keys []string
			for _, n := range check.Items("notices") {
				keys = append(keys, n.S("key"))
			}
			if check.S("conclusion") != "startup_failure" || !slices.Equal(keys, want) ||
				check.S("notices", 0, "params", "image") != "alpine" || check.S("notices", 0, "params", "runner") != "runner1" ||
				strings.Contains(check.S("details"), home) != (os != "linux") {
				t.Errorf("check: %v", check)
			}
		})
	}
}

// A registered image that cannot be checked is not said to be missing.
func TestAnImageThatCannotBeCheckedKeepsItsError(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "images.json"), []byte(`{"alpine":"`+executortest.DigestOf("alpine")+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	w := newRunnerWorld(t, nativeJob("windows", "alpine"), 3, nil)
	if !w.once(runner.WithNative(executortest.NewFake(), reportedNative{&native.HyperV{Home: home, Language: "en", Runtime: brokenRuntime{}}})) {
		t.Fatal("nothing claimed")
	}
	if check := w.check("windows"); !strings.Contains(check.S("details"), "HCS unavailable") || !check.Null("notices") {
		t.Errorf("check: %v", check)
	}
}

// A protected branch's job that no runner took says that its automatic retry
// is queued, not to retry it by hand.
func TestAnAutomaticallyRetriedJobSaysSo(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, func(data string) {
		branviltest.SetCIConfig(t, data, map[string]any{"runner_absent_secs": 2})
	})
	head, pull := queuePipeline(w, "setup")
	merged := w.Want(http.StatusOK, "POST", fmt.Sprintf("%s/pulls/%v/merge", w.RepoPath(), pull.At("number").V), w.Owner,
		map[string]any{"expected_head": head, "expected_base": pull.S("base_sha")})
	first := w.CommitChecks(merged.S("merge_sha")).S("checks", 0, "attempt_id")
	branviltest.Eventually(t, "the job fails for want of a runner", func() bool { return w.Job(first).S("conclusion") == "startup_failure" })
	next := w.CommitChecks(merged.S("merge_sha")).At("checks", 0)
	job := w.Job(first)
	if next.S("status") != "queued" || job.S("notices", 0, "key") != "runners_never_seen" ||
		job.S("notices", 1, "key") != "automatic_retry_queued" || job.S("notices", 1, "params", "attempt") != next.S("attempt_id") ||
		strings.Contains(job.S("details"), "Retry the job") {
		t.Errorf("job %v, next %v", job, next)
	}
}

// Up to max_jobs attempts run at once, each to its own end. The runner
// receives the limit from the Hub on every claim, so a new limit applies to
// the next claim and stops no running job.
func TestTheRunnerRunsUpToMaxJobsAttemptsAtOnce(t *testing.T) {
	t.Parallel()
	var pipeline strings.Builder
	for _, name := range []string{"a", "b", "c", "d"} {
		fmt.Fprintf(&pipeline, "[[jobs]]\nname = %q\nimage = \"alpine\"\ncommands = [\"wait\"]\n\n", name)
	}
	var claims atomic.Int64
	plain := &http.Transport{}
	t.Cleanup(plain.CloseIdleConnections)
	counted := roundTrip(func(req *http.Request) (*http.Response, error) {
		resp, err := plain.RoundTrip(req)
		if strings.HasSuffix(req.URL.Path, "/runner/claim") {
			claims.Add(1)
		}
		return resp, err
	})
	// This tests scheduling, not heartbeats: a long lease.
	w := newRunnerWorld(t, pipeline.String(), 60, counted)
	w.limit(map[string]any{"max_jobs": 2})
	fake := executortest.NewFake()
	fake.Controlled = true
	w.serve(fake)
	type state struct {
		name, status string
		attempt      float64
		id           string
	}
	count := func(seen []state, status string) int {
		return len(slices.DeleteFunc(slices.Clone(seen), func(s state) bool { return s.status != status }))
	}
	// settle waits until done holds of the checks, and every running one
	// has reached the executor's wait (each cancelled one had).
	settle := func(phase string, done func([]state) bool) []state {
		t.Helper()
		var seen []state
		branviltest.Eventually(t, phase, func() bool {
			seen = nil
			for _, c := range w.CommitChecks(w.head).Items("checks") {
				status := c.S("status")
				if !c.Null("conclusion") {
					status = c.S("conclusion")
				}
				seen = append(seen, state{c.S("name"), status, c.N("attempt"), c.S("attempt_id")})
			}
			slices.SortFunc(seen, func(a, b state) int { return strings.Compare(a.name, b.name) })
			return done(seen) && fake.Waiting.Load() == int64(count(seen, "in_progress")+count(seen, "cancelled"))
		})
		return seen
	}
	cancel := func(id string) {
		t.Helper()
		w.Want(http.StatusOK, "POST", fmt.Sprintf("%s/jobs/%s/cancel", w.RepoPath(), id), w.Owner, nil)
		if !fake.Finish(id) {
			t.Fatalf("%s never reached the executor", id)
		}
	}
	running := func(seen []state) []state {
		return slices.DeleteFunc(slices.Clone(seen), func(s state) bool { return s.status != "in_progress" })
	}

	// Two run at once; the others wait in the queue, and the end of one
	// starts the next.
	seen := settle("initial two claims", func(s []state) bool { return count(s, "in_progress") == 2 && count(s, "queued") == 2 })
	cancel(running(seen)[0].id)
	seen = settle("replacement after cancellation", func(s []state) bool {
		return count(s, "cancelled") == 1 && count(s, "in_progress") == 2 && count(s, "queued") == 1
	})
	both := running(seen)
	// With the limit lowered to one, the end of one job leaves the other
	// running and the last queued.
	w.limit(map[string]any{"max_jobs": 1})
	cancel(both[0].id)
	settle("lowered limit after cancellation", func(s []state) bool { return count(s, "cancelled") == 2 && count(s, "in_progress") == 1 })
	before := claims.Load()
	branviltest.Eventually(t, "three more claims", func() bool { return claims.Load()-before >= 3 })
	seen = settle("lowered limit stays effective", func(s []state) bool { return count(s, "in_progress") == 1 && count(s, "queued") == 1 })
	if !slices.Contains(seen, state{both[1].name, "in_progress", 1, both[1].id}) {
		t.Errorf("the other job was interrupted: %v", seen)
	}
	// Raised again, the last starts next to it.
	w.limit(map[string]any{"max_jobs": 2})
	seen = settle("raised limit starts last job", func(s []state) bool { return count(s, "in_progress") == 2 && count(s, "cancelled") == 2 })
	for _, c := range running(seen) {
		if c.attempt != 1 {
			t.Errorf("interrupted: %v", seen)
		}
		cancel(c.id)
	}
	settle("all cancelled", func(s []state) bool { return count(s, "cancelled") == 4 })
}

// A refused token stops the runner, but only once the jobs it runs have
// ended on their own (each stopping and removing its microVM), not by
// dropping them with their VMs.
func TestARefusedTokenLetsTheRunningJobsEndFirst(t *testing.T) {
	t.Parallel()
	w := newRunnerWorld(t, "[[jobs]]\nname = \"a\"\nimage = \"alpine\"\ncommands = [\"wait\"]\n\n[[jobs]]\nname = \"b\"\nimage = \"alpine\"\ncommands = [\"wait\"]\n", 3, nil)
	w.limit(map[string]any{"max_jobs": 2})
	fake := executortest.NewFake()
	served := w.serve(fake)
	// `in_progress` means claimed, not that the executor has started.
	branviltest.Eventually(t, "both jobs reached the executor's wait", func() bool { return fake.Waiting.Load() == 2 })
	w.revoke()
	if err := ended(t, served); err == nil {
		t.Error("the runner served on")
	}
	if n := fake.Stopped.Load(); n != 2 {
		t.Errorf("%d jobs ended on their own", n)
	}
}

// Source fetching is part of the attempt's lifetime too: even after a claim
// is refused, each held request must return and clean up its job
// directory, without ever starting the executor on a failed fetch.
func TestARefusedTokenLetsSourceFetchesEndFirst(t *testing.T) {
	t.Parallel()
	var pipeline strings.Builder
	for _, name := range []string{"a", "b", "c"} {
		fmt.Fprintf(&pipeline, "[[jobs]]\nname = %q\nimage = \"alpine\"\ncommands = [\"wait\"]\n\n", name)
	}
	// Source requests wait before they are sent, so that the revocation
	// reliably makes them fail rather than depending on checkout speed.
	requested := make(chan chan struct{}, 3)
	refused := make(chan struct{}, 1)
	var sourceRefusals atomic.Int64
	plain := &http.Transport{}
	t.Cleanup(plain.CloseIdleConnections)
	gate := roundTrip(func(req *http.Request) (*http.Response, error) {
		source := strings.HasSuffix(req.URL.Path, "/source")
		if source {
			resume := make(chan struct{})
			requested <- resume
			<-resume
		}
		resp, err := plain.RoundTrip(req)
		if err == nil && resp.StatusCode == http.StatusUnauthorized {
			switch {
			case source:
				sourceRefusals.Add(1)
			case strings.HasSuffix(req.URL.Path, "/runner/claim") || strings.HasSuffix(req.URL.Path, "/runner/health"):
				select {
				case refused <- struct{}{}:
				default:
				}
			}
		}
		return resp, err
	})
	w := newRunnerWorld(t, pipeline.String(), 3, gate)
	// Capacity for another claim to observe the refusal while all three
	// source requests are held.
	w.limit(map[string]any{"max_jobs": 4})
	fake := executortest.NewFake()
	served := w.serve(fake)
	var held []chan struct{}
	branviltest.Eventually(t, "three source requests", func() bool {
		select {
		case resume := <-requested:
			held = append(held, resume)
		default:
		}
		return len(held) == 3
	})
	w.revoke()
	branviltest.Eventually(t, "the runner observes the refused token", func() bool {
		select {
		case <-refused:
			return true
		default:
			return false
		}
	})
	jobs := func() int {
		entries, err := os.ReadDir(filepath.Join(w.runner.WorkDir, "jobs"))
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return len(entries)
	}
	// One source fetch returns 401 and cleans up; the runner still lets the
	// other two finish instead of dropping them.
	close(held[2])
	held = held[:2]
	branviltest.Eventually(t, "the first source fetch ended and removed its directory", func() bool { return jobs() == len(held) })
	select {
	case err := <-served:
		t.Fatalf("the runner stopped with source requests held: %v", err)
	default:
	}
	for _, resume := range held {
		close(resume)
	}
	if err := ended(t, served); !errors.Is(err, runner.ErrUnauthorized) || !strings.Contains(err.Error(), "token is not valid") {
		t.Errorf("served: %v", err)
	}
	if ran, refusals, stopped := len(fake.Ran()), sourceRefusals.Load(), fake.Stopped.Load(); ran != 0 || refusals != 3 || stopped != 0 {
		t.Errorf("ran %d, source refusals %d, stopped %d", ran, refusals, stopped)
	}
	if n := jobs(); n != 0 {
		t.Errorf("%d attempts kept their directory", n)
	}
}

func TestTheRunnerLoopReportsResultsCancellationAndAnUnavailableExecutor(t *testing.T) {
	t.Parallel()
	w := newRunnerWorld(t, "[[jobs]]\nname = \"ok\"\nimage = \"alpine\"\ncommands = [\"echo hello from the job\", \"write out/r.txt report\", \"git rev-parse HEAD\", \"git describe --tags\", \"git tag --list\", \"git ls-files\", \"git config --list --local\", \"print-env GB_CI_SHA\", \"print-env GB_CI_VERIFIED_SHA\"]\nverified_sha = true\nartifacts = [{name = \"report\", paths = [\"out/\"]}]\n\n"+
		"[[jobs]]\nname = \"slow\"\nimage = \"alpine\"\ncommands = [\"print-env GB_CI_VERIFIED_SHA\", \"wait\"]\ntimeout_secs = 5000\n", 3, nil)
	sha := w.head
	// A tag of the head, and one of a commit it does not reach.
	w.Git("tag", "-a", "v1", "-m", "v1", sha)
	w.Git("checkout", "-qb", "side")
	w.Git("commit", "-q", "--allow-empty", "-m", "later")
	w.Git("tag", "later")
	w.PushTo(branviltest.Repo, "refs/tags/v1")
	w.PushTo(branviltest.Repo, "refs/tags/later")
	files := w.Git("ls-tree", "-r", "--name-only", sha)
	w.limit(map[string]any{"max_cpus": 3, "max_memory_mib": 2048, "work_quota_mib": 8192, "max_timeout_secs": 100})
	fake := executortest.NewFake()

	// Job "ok": output streamed, artifact collected, success.
	if !w.once(fake) {
		t.Fatal("no attempt ran")
	}
	ok := w.check("ok")
	if ok.S("conclusion") != "success" || !branviltest.Same(ok.At("artifact_names"), `["report"]`) {
		t.Fatalf("ok %v", ok)
	}
	// The executor runs the tag with the runner's CPUs, memory, and work
	// directory quota, and the runner's time limit for a job that gives
	// none.
	if ran := fake.Ran(); ran[0] != (executortest.Ran{Image: "alpine", CPUs: 3, MemoryMiB: 2048, TimeoutSecs: 100, WorkQuotaMiB: 8192}) {
		t.Errorf("ran %v", ran)
	}
	id := ok.S("attempt_id")
	// The attempt records the image it ran on, and the log says so first.
	digest := executortest.DigestOf("alpine")
	if got := w.Job(id).S("image_digest"); got != digest {
		t.Errorf("image digest %s", got)
	}
	log := w.log(id)
	first, rest, found := strings.Cut(log, "\n[guildbotics] queued for ")
	if want := fmt.Sprintf("[guildbotics] attempt 1 of job ok on acme/demo %s (image alpine, 3 cpu, 2048 MiB, timeout 100 s, network off)", sha); !found || first != want {
		t.Errorf("first line %q", first)
	}
	if secs, after, found := strings.Cut(rest, " s\n"); !found || strings.Trim(secs, "0123456789") != "" ||
		!strings.HasPrefix(after, "[guildbotics] image alpine is "+digest+"\n") {
		t.Errorf("log %s", log)
	}
	lines := strings.Split(log, "\n")
	// Each step of the runner's own says how long it took; the work
	// directory is a checkout of the commit with its history and the tags
	// it reaches, and without a remote.
	for _, want := range []string{"[guildbotics] source fetched in ", "[guildbotics] checked out in ", "[guildbotics] artifacts handled in ",
		"hello from the job", "\n" + sha + "\nv1\nv1\n" + files + "\n", "artifact report uploaded (1 file(s))"} {
		if !strings.Contains(log, want) {
			t.Errorf("%q not in %s", want, log)
		}
	}
	if !slices.Contains(lines, "GB_CI_SHA="+sha) || !slices.Contains(lines, "GB_CI_VERIFIED_SHA="+w.Git("rev-parse", "main")) ||
		strings.Contains(log, "later") || strings.Contains(log, "remote.") {
		t.Errorf("log %s", log)
	}
	if _, err := os.Stat(filepath.Join(w.runner.WorkDir, "jobs", id)); err == nil {
		t.Error("the work directory stayed")
	}

	// Job "slow": cancelled through the API while it runs, then again while
	// its check waits for the image cache.
	cancelSlow := func() string {
		t.Helper()
		done := make(chan error, 1)
		go func() {
			ran, err := w.runner.Once(t.Context(), fake)
			if err == nil && !ran {
				err = errors.New("no attempt ran")
			}
			done <- err
		}()
		var slow string
		branviltest.Eventually(t, "slow job running", func() bool {
			c := w.check("slow")
			slow = c.S("attempt_id")
			return c.S("status") == "in_progress"
		})
		w.Want(http.StatusOK, "POST", fmt.Sprintf("%s/jobs/%s/cancel", w.RepoPath(), slow), w.Owner, nil)
		if err := ended(t, done); err != nil {
			t.Fatal(err)
		}
		return slow
	}
	slowID := cancelSlow()
	if slow := w.Job(slowID); slow.S("conclusion") != "cancelled" || slow.S("image_digest") != digest {
		t.Errorf("slow %v", slow)
	}
	// A larger time limit is lowered to the runner's, and the log says so.
	if ran := fake.Ran(); ran[1].TimeoutSecs != 100 {
		t.Errorf("ran %v", ran)
	}
	if log := w.log(slowID); !slices.Contains(strings.Split(log, "\n"), "GB_CI_VERIFIED_SHA=(unset)") ||
		!strings.Contains(log, "[guildbotics] timeout_secs 5000 exceeds the runner limit 100; using 100\n") {
		t.Errorf("slow log %s", log)
	}
	fake.HoldImages.Store(true)
	w.Want(http.StatusOK, "POST", fmt.Sprintf("%s/jobs/%s/retry", w.RepoPath(), slowID), w.Owner, nil)
	waitingID := cancelSlow()
	if waiting := w.Job(waitingID); waiting.S("conclusion") != "cancelled" || !waiting.Null("image_digest") {
		t.Errorf("waiting %v", waiting)
	}
	// Its log still names the attempt it was.
	if log := w.log(waitingID); !strings.HasPrefix(log, "[guildbotics] attempt 2 of job slow on acme/demo ") ||
		!strings.Contains(log, "job ended: cancelled while waiting for the image cache") {
		t.Errorf("waiting log %s", log)
	}
	if n := len(fake.Ran()); n != 2 {
		t.Errorf("the waiting job ran: %d runs", n)
	}
	fake.HoldImages.Store(false)

	// An unusable executor does not take a job away from a ready runner.
	fake.Ready.Store(false)
	w.Want(http.StatusOK, "POST", fmt.Sprintf("%s/jobs/%s/retry", w.RepoPath(), id), w.Owner, nil)
	if w.once(fake) {
		t.Error("an unready executor ran a job")
	}
	if ok := w.check("ok"); ok.N("attempt") != 2 || ok.S("status") != "queued" {
		t.Errorf("ok %v", ok)
	}
	if diagnostics := w.Diagnostics(); !strings.Contains(diagnostics.String(), "executor_unavailable") {
		t.Errorf("diagnostics %v", diagnostics)
	}
	if w.once(fake) {
		t.Error("something was left")
	}
}

type commitShortRunner struct{ *executortest.Fake }

func (commitShortRunner) Run(context.Context, *executor.JobRun, chan<- []byte) executor.Outcome {
	return executor.Outcome{Kind: executor.CommitDeferred, Reason: "commit exhausted before boot"}
}

func TestRunnerReturnsPRCheckOnCommitPressure(t *testing.T) {
	t.Parallel()
	w := newRunnerWorld(t, "[[jobs]]\nname = \"build\"\nimage = \"alpine\"\ncommands = [\"echo done\"]\n", 60, nil)
	fake := executortest.NewFake()
	if !w.once(commitShortRunner{fake}) {
		t.Fatal("no initial claim")
	}
	pending := w.check("build")
	if pending.S("status") != "queued" || !w.once(fake) {
		t.Fatalf("not queued for recovery: %v", pending)
	}
	if got := w.check("build"); got.S("conclusion") != "success" || len(fake.Ran()) != 1 {
		t.Fatalf("after recovery: %v", got)
	}
}

const runnerJob = "[[jobs]]\nname='test'\nimage='alpine'\ncommands=['echo ok']\n"

func TestRunnerReusesOnlyMatchingImages(t *testing.T) {
	t.Parallel()
	w := newRunnerWorld(t, runnerJob, 30, nil)
	e := executortest.NewFake()
	if !w.once(e) || w.check("test").S("conclusion") != "success" {
		t.Fatal("missing source")
	}
	original := w.head
	for _, changed := range []bool{false, true} {
		w.Git("commit", "--allow-empty", "-qm", "same tree")
		w.PushTo(branviltest.Repo, "ci")
		w.head = w.Git("rev-parse", "HEAD")
		e.ChangeImageOnResolve.Store(changed)
		if !w.once(e) {
			t.Fatal("no claim")
		}
		check := w.check("test")
		if changed && check.S("status") == "queued" {
			if !w.once(e) {
				t.Fatal("no execution after deferral")
			}
			check = w.check("test")
		}
		if check.S("conclusion") != "success" {
			t.Fatal(check)
		}
		if changed {
			if !check.Null("reused_from") || len(e.Ran()) != 2 {
				t.Fatal(check)
			}
		} else if check.S("reused_from", "sha") != original || len(e.Ran()) != 1 {
			t.Fatal(check)
		}
	}
}

// cachedMiB is an executor whose jobs each keep 1 MiB of cached data.
type cachedMiB struct{ *executortest.Fake }

func (e cachedMiB) Run(ctx context.Context, job *executor.JobRun, log chan<- []byte) executor.Outcome {
	outcome := e.Fake.Run(ctx, job, log)
	if job.KeptData != nil {
		*job.KeptData = 1 << 20
	}
	return outcome
}

// Under the owner's limit, a job's superseded image goes before the only
// image of another job, though that one was used less recently.
func TestRunnerKeepsTheLatestCacheOfEachJobWithinTheLimit(t *testing.T) {
	t.Parallel()
	job := func(name string) string {
		return "[[jobs]]\nname='" + name + "'\nimage='alpine'\ncommands=['echo ok']\ncache={paths=['deps'],key_files=['.guildbotics-ci.toml']}\n"
	}
	w := newRunnerWorld(t, job("a")+job("b"), 30, nil)
	e := cachedMiB{executortest.NewFake()}
	cache := workspace.NewCache(filepath.Join(w.runner.WorkDir, "cache"), time.Now)
	settled := func(images, jobs int) {
		t.Helper()
		branviltest.Eventually(t, "the cache settles", func() bool {
			w.once(e)
			pending, err := cache.Pending()
			return err == nil && len(pending) == 0
		})
		entries, err := filepath.Glob(filepath.Join(w.runner.WorkDir, "cache", "[0-9a-f]*"))
		groups, _, groupsErr := cache.PublishedGroups()
		if err != nil || groupsErr != nil || len(entries) != images || len(groups) != jobs {
			t.Fatalf("images %v of the jobs %v: %v %v", entries, groups, err, groupsErr)
		}
	}
	merge := func(number int) {
		t.Helper()
		path := landPath(w.World, number)
		w.Want(http.StatusOK, "POST", path+"/merge", w.Owner, mergeInputFor(w.OK(path, w.Owner)))
	}
	for range 2 {
		if !w.once(e) {
			t.Fatal("a job did not run")
		}
	}
	merge(1)
	settled(2, 2)
	w.SyncMain()
	w.head = w.PushChange("next", ".guildbotics-ci.toml", job("a"))
	w.OpenPull("next", []any{})
	if !w.once(e) || !strings.Contains(w.log(w.check("a").S("attempt_id")), "from latest generation ") {
		t.Fatal("the next job did not start from the earlier image")
	}
	w.limit(map[string]any{"cache_max_mib": 2})
	merge(2)
	settled(2, 2)
}

func TestRunnerPublishesPendingCacheOnlyAfterMerge(t *testing.T) {
	t.Parallel()
	w := newRunnerWorld(t, runnerJob+"cache={paths=['deps'],key_files=['README.md']}\n", 30, nil)
	e := executortest.NewFake()
	cache := workspace.NewCache(filepath.Join(w.runner.WorkDir, "cache"), time.Now)
	if !w.once(e) {
		t.Fatal("no job")
	}
	assertCache := func(staged, visible int) {
		t.Helper()
		pending, err := cache.Pending()
		if err != nil || len(pending) != staged {
			t.Fatalf("pending %v: %v", pending, err)
		}
		groups, ok, err := cache.PublishedGroups()
		if err != nil || !ok || len(groups) != visible {
			t.Fatalf("visible %v: %v", groups, err)
		}
	}
	assertCache(1, 0)
	path := landPath(w.World, 1)
	w.Want(200, "POST", path+"/merge", w.Owner, mergeInputFor(w.OK(path, w.Owner)))
	w.once(e)
	assertCache(0, 1)
}
