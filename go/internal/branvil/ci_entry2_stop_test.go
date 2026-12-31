package branvil_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/branvil"
	bt "guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/runner/ci"
)

// Absent runners, expired leases, stops and the supervised runner through
// the service and a scripted runner.

// runningTestAndQueuedLint is a pull request whose `test` is claimed and
// whose `lint` is queued after it; it returns the claimed attempt.
func runningTestAndQueuedLint(t *testing.T, w *bt.World, runner *bt.Runner) bt.J {
	t.Helper()
	w.Land("setup", []bt.File{{Path: ciPipelineFile, Content: bt.Pipeline("test", "lint")}}, nil)
	runner.Drain("success")
	w.SyncMain()
	w.PushChange("feature", "f.txt", "1\n")
	w.OpenPull("feature", []any{})
	for range 2 {
		c := runner.Claim()
		if c == nil {
			t.Fatal("nothing to claim")
		}
		result := "success"
		if c.S("job", "name") == "test" {
			result = "failure"
		}
		if status, v := runner.Finish(*c, result); status != 200 {
			t.Fatalf("finish: %d %v", status, v)
		}
	}
	w.PushChange("feature", "f.txt", "2\n")
	running := runner.NextClaim()
	if name := running.S("job", "name"); name != "test" {
		t.Fatalf("claimed %s first", name)
	}
	return running
}

// testCheck is pull request n's check test.
func testCheck(t *testing.T, w *bt.World, n uint64) bt.J { return bt.Check(t, w.Checks(n), "test") }

// waitStopping waits until the diagnostics say the service is stopping.
func waitStopping(t *testing.T, w *bt.World) {
	t.Helper()
	bt.Eventually(t, "stopping", func() bool { return w.Diagnostics().S("runner", "state") == "stopping" })
}

func TestNoRunnerMeansStartupFailureNotWaitingForever(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, func(data string) { bt.SetCIConfig(t, data, map[string]any{"runner_absent_secs": 2}) })
	w.Land("setup", []bt.File{{Path: ciPipelineFile, Content: bt.Pipeline("test")}}, nil)
	w.SyncMain()
	w.PushChange("feature", "f.txt", "1\n")
	n := numberOf(w.OpenPull("feature", []any{}))
	bt.Eventually(t, "startup_failure", func() bool { return testCheck(t, w, n).S("conclusion") == "startup_failure" })
	if check := testCheck(t, w, n); !strings.Contains(check.S("details"), "No CI runner") {
		t.Errorf("check: %v", check)
	}
	if diag := w.Diagnostics(); diag.S("runner", "state") != "no_runner" {
		t.Errorf("diagnostics: %v", diag)
	}
}

// A macOS job waits for the Mac that has the image, across a
// restart of the service and the Mac's own update, while a job any Linux
// runner could take fails. It fails too once nobody can be waited for.
func TestAJobForADisconnectedMacWaitsUntilItReturns(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, func(data string) { bt.SetCIConfig(t, data, map[string]any{"runner_absent_secs": 1}) })
	mac := bt.NewRunner(w, "macbook")
	w.PushChange("feature", ciPipelineFile, strings.Replace(bt.Pipeline("test"), "image =", "os = \"macos\"\nimage =", 1)+bt.Pipeline("linux"))
	n := numberOf(w.OpenPull("feature", []any{}))
	ready := bt.RunnerReport()
	ready.Images[0].OS = ci.MacOS
	check := func(name string) bt.J { return bt.Check(t, w.Checks(n), name) }
	run := func() {
		t.Helper()
		var claim *bt.J
		bt.Eventually(t, "the Mac claims its job", func() bool {
			claim = mac.ClaimWith(ready)
			return claim != nil
		})
		if status, v := mac.Finish(*claim, "success"); status != 200 {
			t.Fatalf("finish: %d %v", status, v)
		}
	}
	// waits pushes a commit and waits until the sweep failed its Linux job.
	waits := func(content string) {
		t.Helper()
		w.PushChange("feature", "f.txt", content)
		bt.Eventually(t, "the Linux job fails", func() bool { return check("linux").S("conclusion") == "startup_failure" })
		if c := check("test"); c.S("status") != "queued" || !bt.Same(c.At("awaited_runners"), `["macbook"]`) {
			t.Fatalf("the Mac's job: %v", c)
		}
	}
	// The Mac has told of its image, and has run no job yet.
	idle := ready
	idle.Accept = false
	mac.ClaimWith(idle)
	w.Restart()
	mac.URL = w.URL
	// Another Mac that has the image but no CI does not end the wait.
	off := bt.NewRunner(w, "idle-mac")
	w.Want(http.StatusOK, "PUT", "/admin/ci/runners/idle-mac/ci", w.Owner, map[string]any{"enabled": false})
	off.ClaimWith(ready)
	waits("1\n")
	old := ready
	old.Version, old.Accept = "older build", false
	if claim := mac.ClaimWith(old); claim != nil {
		t.Fatalf("an older build claimed %v", claim)
	}
	if c := check("test"); !bt.Same(c.At("awaited_runners"), `["macbook"]`) {
		t.Errorf("while the Mac updates: %v", c)
	}
	// Back, it has some time to become ready.
	starting := ready
	starting.ExecutorState, starting.Images = ci.ExecutorUnavailable, ready.Images[:0]
	mac.ClaimWith(starting)
	if c := check("test"); !bt.Same(c.At("awaited_runners"), `["macbook"]`) {
		t.Errorf("while the Mac's executor starts: %v", c)
	}
	run()
	if c := check("test"); c.S("conclusion") != "success" || !c.Null("awaited_runners") {
		t.Errorf("after the Mac returned: %v", c)
	}

	waits("2\n")
	w.Want(http.StatusOK, "PUT", "/admin/ci/runners/macbook/ci", w.Owner, map[string]any{"enabled": false})
	bt.Eventually(t, "CI off fails the job", func() bool { return check("test").S("conclusion") == "startup_failure" })
	w.Want(http.StatusOK, "PUT", "/admin/ci/runners/macbook/ci", w.Owner, map[string]any{"enabled": true})

	w.PushChange("feature", "f.txt", "3\n")
	broken := ready
	broken.Images, broken.NativeDetail = ready.Images[:0], &ci.NativeDetail{OS: ci.MacOS, Detail: "Softnet has no permission"}
	off.ClaimWith(broken)
	bt.Eventually(t, "a connected Mac without its image fails the job", func() bool {
		mac.ClaimWith(broken)
		return check("test").S("conclusion") == "startup_failure"
	})
	if c := check("test"); !strings.Contains(c.S("details"), "the image is not registered. Diagnostics: “Softnet has no permission") ||
		strings.Contains(c.S("details"), "guildbotics runner pull") {
		t.Errorf("details: %v", c)
	}
}

func TestAnExpiredLeaseRequeuesOnceAndARestartHandlesOrphans(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, func(data string) { bt.SetCIConfig(t, data, map[string]any{"runner_absent_secs": 600}) })
	runner := bt.NewRunner(w, "runner1")
	w.Land("setup", []bt.File{{Path: ciPipelineFile, Content: bt.Pipeline("test")}}, nil)
	// Finish main's verification run before shortening the lease.
	runner.Drain("success")

	// Use the default lease for setup, then shorten it for the attempts
	// that expire.
	w.Stop()
	bt.SetCIConfig(t, w.Data, map[string]any{"lease_secs": 2})
	w.Restart()
	runner = bt.RunnerAt(t, w.URL, runner.Token)
	w.PushChange("feature", "f.txt", "1\n")
	p := w.OpenPull("feature", []any{})
	n := numberOf(p)
	first := runner.Claim()
	if first == nil || first.S("sha") != p.S("head_sha") || first.N("lease_secs") != 2 {
		t.Fatalf("first claim: %v", first)
	}
	// The runner goes silent; its lease expires and the job is queued again.
	bt.Eventually(t, "re-queue", func() bool { return testCheck(t, w, n).N("attempt") == 2 })
	if check := testCheck(t, w, n); check.S("status") != "queued" {
		t.Errorf("check: %v", check)
	}
	if old := w.Job(first.S("attempt_id")); old.S("conclusion") != "cancelled" || !strings.Contains(old.S("details"), "Interrupted") {
		t.Errorf("old attempt: %v", old)
	}
	// The silent runner comes back: its result is refused.
	if status, _ := runner.Finish(*first, "success"); status != 409 {
		t.Errorf("finish: %d", status)
	}
	if status, _ := runner.Heartbeat(*first); status != 409 {
		t.Errorf("heartbeat: %d", status)
	}
	if status, _ := runner.Raw("GET", *first, "source", nil); status != 409 {
		t.Errorf("source: %d", status)
	}

	// Stop with attempt 2 active, then wait until its recorded lease expires.
	second := runner.Claim()
	if second == nil || second.N("attempt") != 2 {
		t.Fatalf("second claim: %v", second)
	}
	expires, err := time.Parse(time.RFC3339Nano, second.S("expires_at"))
	if err != nil {
		t.Fatal(err)
	}
	w.Stop()
	bt.Eventually(t, "the stopped service's lease expires", func() bool { return time.Now().After(expires) })
	w.Restart()
	runner = bt.RunnerAt(t, w.URL, runner.Token)
	bt.Eventually(t, "interrupted twice", func() bool { return testCheck(t, w, n).S("conclusion") == "cancelled" })
	if check := testCheck(t, w, n); check.N("attempt") != 2 || !strings.Contains(check.S("details"), "twice") {
		t.Errorf("check: %v", check)
	}
	if status, _ := runner.Finish(*second, "success"); status != 409 {
		t.Errorf("finish: %d", status)
	}
	if c := runner.Claim(); c != nil {
		t.Errorf("claimed %v", c)
	}
	// The indexes still match the records after all of it.
	w.Stop()
	var out strings.Builder
	if err := branvil.Check(w.Data, &out); err != nil {
		t.Errorf("check: %v\n%s", err, out.String())
	}
}

func TestAStoppingServiceGivesOutNoJobAndWaitsForTheRunningOnes(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	runner := bt.NewRunner(w, "runner1")
	running := runningTestAndQueuedLint(t, w, runner)
	stop := w.Terminate()
	waitStopping(t, w)
	// The queued job waits; the running one reports and finishes as usual.
	if c := runner.Claim(); c != nil {
		t.Errorf("claimed %v", c)
	}
	if status, _ := runner.Heartbeat(running); status != 200 {
		t.Errorf("heartbeat: %d", status)
	}
	if status, _ := runner.Finish(running, "success"); status != 200 {
		t.Errorf("finish: %d", status)
	}
	if code := stop.Wait(); code != 0 {
		t.Errorf("exit %d", code)
	}
	// The queued job runs after the next start.
	w.Restart()
	if c := bt.RunnerAt(t, w.URL, runner.Token).Claim(); c == nil || c.S("job", "name") != "lint" {
		t.Errorf("claim after the restart: %v", c)
	}
}

func TestAJobStillRunningWhenTheStopWaitEndsIsQueuedAgainInItsPlace(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, func(data string) { bt.SetCIConfig(t, data, map[string]any{"stop_wait_secs": 1}) })
	runner := bt.NewRunner(w, "runner1")
	running := runningTestAndQueuedLint(t, w, runner)
	// It says that it cut a job off.
	if code := w.Terminate().Wait(); code != 3 {
		t.Errorf("exit %d", code)
	}
	w.Restart()
	runner = bt.RunnerAt(t, w.URL, runner.Token)
	if again := runner.Claim(); again == nil || again.S("job", "name") != "test" || again.N("attempt") != 2 {
		t.Errorf("claim after the restart: %v", again)
	}
	old := w.Job(running.S("attempt_id"))
	details := old.S("details")
	if old.S("conclusion") != "cancelled" || !strings.Contains(details, "GuildBotics stopped") || !strings.Contains(details, "in its place") {
		t.Errorf("old attempt: %v", old)
	}
	if status, _ := runner.Finish(running, "success"); status != 409 {
		t.Errorf("finish: %d", status)
	}
}

func TestSigintStopsAServiceThatWaitsForItsRunningJobsAtOnce(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	runner := bt.NewRunner(w, "runner1")
	runningTestAndQueuedLint(t, w, runner)
	stop := w.Terminate()
	waitStopping(t, w)
	stop.Interrupt()
	if code := stop.Wait(); code != 0 {
		t.Errorf("exit %d", code)
	}
}

func TestTheAutomaticRunnerStartingAgainQueuesTheJobsItsPredecessorHeldInTheirPlace(t *testing.T) {
	t.Parallel()
	// Long leases: what follows is not their expiry. A runtime home of its
	// own: without a runtime the automatic runner leaves work queued for a
	// ready runner instead of taking incompatible attempts.
	w := bt.NewWorld(t, func(data string) {
		bt.SetCIConfig(t, data, map[string]any{"lease_secs": 600, "runner": "auto"})
	})
	// As the automatic runner, which dies with its service.
	runner := bt.NewRunner(w, branvil.HubRunnerName)
	held := runningTestAndQueuedLint(t, w, runner)
	w.Restart()
	w.SuperviseHubRunner(bt.HubRunnerChild(t))
	heldID := held.S("attempt_id")
	bt.Eventually(t, "interrupted at the start", func() bool { return w.Job(heldID).S("conclusion") == "cancelled" })
	if details := w.Job(heldID).S("details"); !strings.Contains(details, "automatic runner stopped") || !strings.Contains(details, "in its place") {
		t.Errorf("held attempt: %s", details)
	}
	ready := bt.NewRunner(w, "ready-runner")
	first := ready.NextClaim()
	if first.S("job", "name") != "test" {
		t.Errorf("first: %v", first)
	}
	if status, _ := ready.Finish(first, "success"); status != 200 {
		t.Errorf("finish: %d", status)
	}
	second := ready.NextClaim()
	if second.S("job", "name") != "lint" {
		t.Errorf("second: %v", second)
	}
	if status, _ := ready.Finish(second, "success"); status != 200 {
		t.Errorf("finish: %d", status)
	}
	// Its next attempt was taken before lint, queued after it.
	sha := held.S("sha")
	bt.Eventually(t, "both taken", func() bool {
		for _, c := range w.CommitChecks(sha).Items("checks") {
			if c.S("status") != "completed" {
				return false
			}
		}
		return true
	})
	list := w.CommitChecks(sha)
	test, lint := bt.Check(t, list, "test"), bt.Check(t, list, "lint")
	if test.N("attempt") != 2 || test.S("attempt_id") != first.S("attempt_id") || test.S("runner") != "ready-runner" {
		t.Errorf("test: %v", test)
	}
	if runner := w.Job(test.S("attempt_id")).S("runner"); runner != "ready-runner" {
		t.Errorf("the rerun ran on %s", runner)
	}
	if runner := w.Job(heldID).S("runner"); runner != branvil.HubRunnerName {
		t.Errorf("the held attempt ran on %s", runner)
	}
	if testAt, lintAt := w.Job(test.S("attempt_id")).S("started_at"), w.Job(lint.S("attempt_id")).S("started_at"); testAt > lintAt {
		t.Errorf("test %s, lint %s", testAt, lintAt)
	}
}
