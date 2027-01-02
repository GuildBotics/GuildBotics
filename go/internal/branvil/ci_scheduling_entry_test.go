package branvil_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	bt "guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/runner/ci"
)

func nextHead(t *testing.T, r *bt.Runner, head string) bt.J {
	t.Helper()
	job := r.NextClaim()
	if job.S("sha") != head {
		t.Fatalf("claimed %s on %s, want %s", job.S("job", "name"), job.S("sha"), head)
	}
	return job
}

func TestClaimsFollowCurrentReviewsDraftsAndProtection(t *testing.T) {
	t.Parallel()
	w := newCIWorld(t)
	r := bt.NewRunner(w.World, "worker")
	draft := w.PushChange("draft", ciPipelineFile, bt.Pipeline("check"))
	w.Want(201, "POST", w.RepoPath()+"/pulls", w.Mira, map[string]any{"head": "draft", "title": "Draft", "draft": true})
	open := func(branch string) (string, uint64) {
		head := w.PushChange(branch, branch, "edit")
		return head, number(w.OpenPull(branch, []any{}))
	}
	changes, n := open("changes")
	requestChanges(w.World, w.PullPath(n), changes, "Please fix")
	answered, a := open("answered")
	requestChanges(w.World, w.PullPath(a), answered, "Please explain")
	w.Want(201, "POST", w.PullPath(a)+"/comments", w.Mira, map[string]any{"body": "Here is why"})
	normal, _ := open("normal")
	approved, b := open("approved")
	if w.review(b, w.Rowan, "approve", approved) != 201 {
		t.Fatal("review refused")
	}
	protected := w.PushChange("release", "release", "edit")
	w.Want(200, "PATCH", w.RepoPath(), w.Owner, map[string]any{"revision": w.OK(w.RepoPath(), w.Owner).N("revision"), "protected_branches": []string{"release"}})
	w.OpenPull("release", []any{})
	finishOK(t, r, nextHead(t, r, protected), "failure")
	spare := bt.NewRunner(w.World, "spare")
	finishOK(t, spare, nextHead(t, spare, protected), "success")
	for _, head := range []string{approved, answered, normal, changes, draft} {
		finishOK(t, r, nextHead(t, r, head), "success")
	}
}

func TestRequiredFailureDefersRemainingWorkUntilRetry(t *testing.T) {
	t.Parallel()
	w := newCIWorld(t)
	r := bt.NewRunner(w.World, "worker")
	w.land("setup", nil, ciPipelineFile, bt.RequiredPipeline("test")+bt.Pipeline("extra"))
	r.Drain("success")
	head := w.PushChange("feature", "a", "change")
	n := number(w.OpenPull("feature", []any{}))
	failed := nextHead(t, r, head)
	if failed.S("job", "name") != "test" {
		t.Fatal("expected test first")
	}
	finishOK(t, r, failed, "failure")
	other := w.PushChange("other", "other", "change")
	w.OpenPull("other", []any{})
	finishOK(t, r, nextHead(t, r, other), "success")
	if !strings.Contains(bt.Check(t, w.Checks(n), "extra").S("details"), "test") {
		t.Fatal("missing reason for deferral")
	}
	status, v := w.retry(failed.S("attempt_id"), w.Mira, map[string]any{})
	wantStatus(t, status, 200, v, "retry")
	if got := nextHead(t, r, head); got.S("job", "name") != "extra" {
		t.Fatal("expected the original queued job")
	}
}

func TestOnlyFailedMainJobOvertakesPullWorkOnRetry(t *testing.T) {
	t.Parallel()
	w := newCIWorld(t)
	r := bt.NewRunner(w.World, "worker")
	main := w.land("setup", nil, ciPipelineFile, bt.Pipeline("test", "slow"))
	other := w.PushChange("other", "edit", "change")
	w.OpenPull("other", []any{})
	finishOK(t, r, nextHead(t, r, other), "success")
	finishOK(t, r, nextHead(t, r, other), "success")
	first := nextHead(t, r, main)
	newer := w.PushChange("newer", "more", "change")
	w.OpenPull("newer", []any{})
	finishOK(t, r, first, "failure")
	spare := bt.NewRunner(w.World, "spare")
	retry := nextHead(t, spare, main)
	if retry.S("job", "name") != first.S("job", "name") || !retry.Null("reuse") || retry.B("reuse_only") {
		t.Fatal("expected a fresh retry of the failed job")
	}
	finishOK(t, spare, retry, "success")
	nextHead(t, r, newer)
}

func TestBranchDeletionOnlyCancelsRetriesAlreadyQueued(t *testing.T) {
	t.Parallel()
	w := newCIWorld(t)
	r := bt.NewRunner(w.World, "worker")
	head := w.PushChange("feature", ciPipelineFile, bt.Pipeline("test"))
	w.OpenPull("feature", []any{})
	first := nextHead(t, r, head)
	finishOK(t, r, first, "failure")
	retry := func(id string) string {
		status, v := w.retry(id, w.Owner, map[string]any{})
		wantStatus(t, status, 200, v, "retry")
		return v.S("id")
	}
	before := retry(first.S("attempt_id"))
	w.pushRef(":refs/heads/feature")
	if got := w.Job(before); got.S("conclusion") != "cancelled" {
		t.Fatalf("retry before deletion: %v", got)
	}
	after := retry(before)
	if got := nextHead(t, r, head); got.S("attempt_id") != after {
		t.Fatalf("retry after deletion: %s", got.S("attempt_id"))
	}
}

func TestFullQueueRejectsRetriesAndAdmitsWaitingHeads(t *testing.T) {
	t.Parallel()
	w := ciWorld{bt.NewWorld(t, func(data string) { bt.SetCIConfig(t, data, map[string]any{"queue_max": 1}) })}
	r := bt.NewRunner(w.World, "worker")
	first := w.PushChange("first", ciPipelineFile, bt.Pipeline("test"))
	w.OpenPull("first", []any{})
	second := w.PushChange("second", "file", "change")
	n := number(w.OpenPull("second", []any{}))
	if check := bt.Check(t, w.Checks(n), "test"); check.S("status") != "queued" || !strings.Contains(check.S("details"), "Waiting for room") || !check.Null("attempt_id") {
		t.Fatalf("waiting check: %v", check)
	}
	job := nextHead(t, r, first)
	finishOK(t, r, job, "failure")
	bt.Eventually(t, "second job admitted", func() bool { return bt.Check(t, w.Checks(n), "test").S("attempt_id") != "" })
	status, v := w.retry(job.S("attempt_id"), w.Owner, map[string]any{})
	wantStatus(t, status, 503, v, "full queue")
	nextHead(t, r, second)
}

func TestRunnerPreparationIsVisibleOnlyWhileEnabledAndCurrent(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	r := bt.NewRunner(w, "remote")
	enable := func(on bool) {
		w.Want(200, "PUT", "/admin/ci/runners/remote/member-runs", w.Owner, map[string]any{"enabled": on})
	}
	view := func() bt.J {
		return bt.RunnerRow(t, w.OK("/admin/diagnostics", w.Owner), "remote").At("member_run_preparation")
	}
	enable(true)
	report := bt.RunnerReport()
	state := ci.PreparationState{State: ci.PreparationFailed, Reason: ci.FailureSnapshot}
	report.MemberRuns = &ci.MemberInventory{Checkouts: []string{}, Preparation: &state}
	r.ClaimWith(report)
	if got := view(); got.S("state") != string(state.State) || got.S("reason") != string(state.Reason) {
		t.Fatalf("failed preparation: %v", got)
	}
	state = ci.PreparationState{State: ci.PreparationReady}
	r.ClaimWith(report)
	if got := view(); got.S("state") != string(state.State) {
		t.Fatalf("recovery: %v", got)
	}
	enable(false)
	if view().V != nil {
		t.Fatal("disabled preparation still shown")
	}
	enable(true)
	report.Version = "obsolete"
	r.ClaimWith(report)
	if view().V != nil {
		t.Fatal("incompatible preparation still shown")
	}
}

func TestOfflineRunnerKeepsLastContactButHidesPreparation(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, func(data string) { bt.SetCIConfig(t, data, map[string]any{"runner_absent_secs": 2}) })
	r := bt.NewRunner(w, "remote")
	w.Want(200, "PUT", "/admin/ci/runners/remote/member-runs", w.Owner, map[string]any{"enabled": true})
	report := bt.RunnerReport()
	report.MemberRuns = &ci.MemberInventory{Checkouts: []string{}, Preparation: &ci.PreparationState{State: ci.PreparationReady}}
	r.ClaimWith(report)
	bt.Eventually(t, "runner goes offline", func() bool {
		row := bt.RunnerRow(t, w.OK("/admin/diagnostics", w.Owner), "remote")
		return row.S("connection") == "offline" && !row.Null("last_seen_at") && row.Null("member_run_preparation")
	})
}

func TestAnotherRunnerTakesWorkDuringDiskPause(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	low, peer := bt.NewRunner(w, "low"), bt.NewRunner(w, "peer")
	head := w.PushChange("feature", ciPipelineFile, bt.Pipeline("test"))
	w.OpenPull("feature", []any{})
	report := machineReport()
	report.Machine.Disk = &ci.Disk{Total: 256 << 30, Available: 52 << 30, MeasuredAt: time.Now()}
	if low.ClaimWith(report) != nil || !bt.RunnerRow(t, w.CISettings(), "low").B("disk_paused") {
		t.Fatal("runner did not pause")
	}
	nextHead(t, peer, head)
}

func machineReport() ci.RunnerReport {
	report := bt.RunnerReport()
	report.Machine = &ci.Machine{LogicalCPUs: 16, TotalMemoryMiB: 32768, AvailableMemoryMiB: 24576}
	return report
}

func TestCommitBudgetReservesPendingVMUntilReportedStarted(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	r := bt.NewParallelRunner(w, "windows")
	limits := w.CISettings().At("limits").V.(map[string]any)
	limits["max_jobs"], limits["max_memory_mib"] = 2, 8192
	w.Want(200, "PUT", "/admin/ci/runners/windows/limits", w.Owner, limits)
	w.PushChange("feature", ciPipelineFile, bt.Pipeline("first", "second"))
	w.OpenPull("feature", []any{})
	report := machineReport()
	report.MaxJobs = 2
	// 3277 MiB host reserve plus 8192 + 128 MiB per pending VM.
	commit := &ci.CommitMemory{AvailableMiB: 11596, StartedAttempts: []string{}}
	report.Machine.Commit = commit
	if r.ClaimWith(report) != nil {
		t.Fatal("started short of commit memory")
	}
	commit.AvailableMiB++
	first := r.ClaimWith(report)
	if first == nil || r.ClaimWith(report) != nil {
		t.Fatal("expected exactly one pending VM")
	}
	commit.StartedAttempts = []string{first.S("attempt_id")}
	second := r.ClaimWith(report)
	if second == nil || second.S("job", "name") == first.S("job", "name") {
		t.Fatal("started VM counted twice")
	}
	// The recorded explanation keeps the initial shortfall during the refresh interval.
	if wait := w.Job(second.S("attempt_id")).At("runner_deferrals", "windows"); wait.N("commit_shortfall_mib") != 1 {
		t.Fatalf("pending VM deferral: %v", wait)
	}
}

func TestRAMPairingRespectsEarlierWork(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	small, large := bt.NewRunner(w, "small"), bt.NewRunner(w, "large")
	limits := w.CISettings().At("limits").V.(map[string]any)
	limits["max_memory_mib"] = 8192
	w.Want(200, "PUT", "/admin/ci/runners/large/limits", w.Owner, limits)
	earlier := w.PushChange("early", ciPipelineFile, bt.Pipeline("early"))
	w.OpenPull("early", []any{})
	w.PushChange("pair", ciPipelineFile, bt.Pipeline("build")+`tmpfs_mib=2048
ram_workspace={paths=["target"], max_mib=4608}
cache={paths=["target"]}
`+bt.Pipeline("lint"))
	w.OpenPull("pair", []any{})
	report := machineReport()
	first := large.ClaimWith(report)
	if first == nil || first.S("sha") != earlier {
		t.Fatal("RAM preference displaced earlier work")
	}
	finishOK(t, large, *first, "success")
	// The smaller machine polls first. Leave build to the one with RAM.
	if got := small.ClaimWith(report); got == nil || got.S("job", "name") != "lint" {
		t.Fatal("small runner did not take lint")
	}
	if got := large.ClaimWith(report); got == nil || got.S("job", "name") != "build" {
		t.Fatal("large runner did not take build")
	}
}

func TestNewHeadPrioritizesPreviousBranchFailureOverNewAndPassingJobs(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	r := bt.NewRunner(w, "worker")
	w.PushChange("feature", ciPipelineFile, bt.Pipeline("pass", "fail"))
	w.OpenPull("feature", []any{})
	finishOK(t, r, claimed(t, r), "success")
	finishOK(t, r, claimed(t, r), "failure")
	head := w.PushChange("feature", ciPipelineFile, bt.Pipeline("pass", "new", "fail"))
	for _, name := range []string{"fail", "new", "pass"} {
		job := nextHead(t, r, head)
		if got := job.S("job", "name"); got != name {
			t.Fatalf("claimed %s, want %s", got, name)
		}
		finishOK(t, r, job, "success")
	}
}

func TestMainRepairOvertakesHeldPullsAndReturnsWhenMergeFails(t *testing.T) {
	t.Parallel()
	w := newCIWorld(t)
	runners := []*bt.Runner{bt.NewRunner(w.World, "first"), bt.NewRunner(w.World, "second")}
	bad := w.land("broken", nil, ciPipelineFile, bt.Pipeline("test"))
	failMain := func(head string) {
		t.Helper()
		for i := range 4 {
			r := runners[i%2]
			finishOK(t, r, nextHead(t, r, head), "failure")
		}
		awaitVerification(w.World, head, "failed")
	}
	failMain(bad)
	var ticket string
	bt.Eventually(t, "repair created", func() bool {
		key := w.OK(w.RepoPath()+"/verification", w.Owner).N("repair", "number")
		if key == 0 {
			return false
		}
		ticket = fmt.Sprintf("%s/tickets/%.0f", w.RepoPath(), key)
		return true
	})
	w.Want(200, "PATCH", w.RepoPath(), w.Owner, map[string]any{"revision": w.OK(w.RepoPath(), w.Owner).N("revision"), "required_approvals": 1, "hold_while_failing": true})
	open := func(branch string, links []any, approve bool) (string, uint64) {
		w.Git("checkout", "-q", "main")
		head := w.PushChange(branch, branch, "change")
		n := number(w.OpenPull(branch, links))
		if approve && w.review(n, w.Rowan, "approve", head) != 201 {
			t.Fatal("approval refused")
		}
		return head, n
	}
	normal, _ := open("normal", []any{}, false)
	approved, _ := open("approved", []any{}, true)
	fix, n := open("repair", []any{map[string]any{"url": w.OK(ticket, w.Owner).S("url"), "closes": false}}, true)
	for _, head := range []string{fix, normal, approved} {
		finishOK(t, runners[0], nextHead(t, runners[0], head), "success")
	}
	w.Want(200, "PUT", ticket+"/board", w.Owner, map[string]any{"lane": "new"})
	// A squash has its own verification, even though the head passed.
	merged := w.Want(200, "POST", w.PullPath(n)+"/merge", w.Owner, map[string]any{"method": "squash", "expected_head": fix, "expected_base": bad}).S("merge_sha")
	failMain(merged)
	bt.Eventually(t, "linked failure returns repair to ready", func() bool {
		if w.OK(ticket, w.Owner).S("lane") != "ready" {
			return false
		}
		for _, c := range w.OK(ticket+"/comments", w.Owner).Items("items") {
			if strings.Contains(c.S("body"), fmt.Sprintf("!%d (linked here)", n)) && strings.Contains(c.S("body"), merged[:7]) {
				return true
			}
		}
		return false
	})
}
