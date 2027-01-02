package branvil_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/branvil"
	bt "guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/branvil/store"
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

func failMainJob(t *testing.T, runners []*bt.Runner, head string) {
	t.Helper()
	for i := range 4 {
		r := runners[i%2]
		finishOK(t, r, nextHead(t, r, head), "failure")
	}
}

func TestNewHeadOrdersJobsByBranchHistoryAndDuration(t *testing.T) {
	t.Parallel()
	w := newCIWorld(t)
	r := bt.NewRunner(w.World, "worker")
	main := w.land("setup", nil, ciPipelineFile, bt.Pipeline("slow", "fail"))
	finishOK(t, r, nextHead(t, r, main), "success")
	failMainJob(t, []*bt.Runner{r, bt.NewRunner(w.World, "spare")}, main)
	awaitVerification(w.World, main, "failed")

	run := func(head, name, result string) {
		t.Helper()
		job := nextHead(t, r, head)
		if got := job.S("job", "name"); got != name {
			t.Fatalf("claimed %s, want %s", got, name)
		}
		finishOK(t, r, job, result)
	}
	// A protected failure ties with a new job in pipeline order.
	first := w.PushChange("feature", ciPipelineFile, bt.Pipeline("slow", "fast", "fail"))
	w.OpenPull("feature", []any{})
	run(first, "fast", "success")
	run(first, "fail", "failure")
	run(first, "slow", "success")

	// Control the recorded durations independently of HTTP latency.
	w.Stop()
	bt.EditRecords(t, branvil.Layout(w.Data).DB(), store.CIAttempts, func(a map[string]any) {
		if a["sha"] == first && a["conclusion"] == "success" {
			a["started_at"] = "2026-01-01T00:00:00Z"
			a["finished_at"] = "2026-01-01T00:00:01Z"
			if a["job"].(map[string]any)["name"] == "slow" {
				a["finished_at"] = "2026-01-01T00:00:10Z"
			}
		}
	})
	w.Restart()
	r = bt.RunnerAt(t, w.URL, r.Token)
	// Push both commits together so the immediate parent has no CI run.
	w.Git("commit", "--allow-empty", "-qm", "unregistered change")
	second := w.PushChange("feature", ciPipelineFile, bt.Pipeline("slow", "new", "fail", "fast"))
	for _, name := range []string{"fail", "new", "fast", "slow"} {
		run(second, name, "success")
	}
}

func TestMainRepairOvertakesHeldPullsAndReturnsWhenMergeFails(t *testing.T) {
	t.Parallel()
	w := newCIWorld(t)
	runners := []*bt.Runner{bt.NewRunner(w.World, "first"), bt.NewRunner(w.World, "second")}
	bad := w.land("broken", nil, ciPipelineFile, bt.Pipeline("test"))
	failMainJob(t, runners, bad)
	awaitVerification(w.World, bad, "failed")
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
	normal, first := open("normal", []any{}, false)
	approved, last := open("approved", []any{}, true)
	fix, n := open("repair", []any{map[string]any{"url": w.OK(ticket, w.Owner).S("url"), "closes": false}}, true)
	for _, head := range []string{fix, normal, approved} {
		finishOK(t, runners[0], nextHead(t, runners[0], head), "success")
	}
	w.Want(200, "PATCH", w.RepoPath(), w.Owner, map[string]any{"revision": w.OK(w.RepoPath(), w.Owner).N("revision"), "required_approvals": 0, "hold_while_failing": false})
	// Each squash has its own verification, even though the head passed.
	merge := func(pull uint64, head, base string) string {
		t.Helper()
		return w.Want(200, "POST", w.PullPath(pull)+"/merge", w.Owner, map[string]any{"method": "squash", "expected_head": head, "expected_base": base}).S("merge_sha")
	}
	checkRepair := func(lane string, count int) []bt.J {
		t.Helper()
		// Verification queues the repair before the ticket is updated.
		bt.Eventually(t, "repair processed", func() bool {
			var pending [][]byte
			if err := w.Service.App.Store.Read(func(r *store.Reader) error {
				var err error
				pending, err = r.PrefixKeys(store.RepairPending, nil)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			return len(pending) == 0
		})
		if got := w.OK(ticket, w.Owner).S("lane"); got != lane {
			t.Errorf("repair lane %s, want %s", got, lane)
		}
		var reports []bt.J
		for _, comment := range w.OK(ticket+"/comments", w.Owner).Items("items") {
			if comment.Null("meta", "repair_hint") {
				reports = append(reports, comment)
			}
		}
		if len(reports) != count {
			t.Fatalf("repair reports %d, want %d", len(reports), count)
		}
		return reports
	}
	other := w.Want(201, "POST", w.RepoPath()+"/tickets", w.Owner, map[string]any{"title": "Ordinary work", "lane": "ready"})
	w.Want(200, "PUT", ticket+"/board", w.Owner, map[string]any{"lane": "new"})
	before := merge(first, normal, bad)
	awaitVerification(w.World, before, "running")
	merged := merge(n, fix, before)
	failMainJob(t, runners, before)
	awaitVerification(w.World, merged, "running")
	checkRepair("new", 0)

	failMainJob(t, runners, merged)
	awaitVerification(w.World, merged, "failed")
	report := checkRepair("ready", 1)[0]
	cards := w.OK("/workspaces/acme/board/cards?lane=ready", w.Owner)
	if got := keysOf(cards.At("items")); len(got) != 2 || got[0] != w.OK(ticket, w.Owner).S("key") || got[1] != other.S("key") {
		t.Fatalf("expected repair first, got %v", got)
	}
	body := report.S("body")
	if !strings.Contains(body, fmt.Sprintf("!%d (linked here)", n)) || !strings.Contains(body, merged[:7]) {
		t.Fatalf("missing linked failure: %s", body)
	}
	w.Want(200, "PUT", ticket+"/board", w.Owner, map[string]any{"lane": "new"})
	after := merge(last, approved, merged)
	failMainJob(t, runners, after)
	awaitVerification(w.World, after, "failed")
	if checkRepair("new", 1)[0].S("id") != report.S("id") {
		t.Fatal("linked failure report replaced")
	}
}
