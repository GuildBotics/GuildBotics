package branvil_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"guildbotics/go/internal/branvil/branviltest"
)

// The CI against a real service and real Git, driven by a scripted runner
// over the runner API.

// ciMark is text with its jobs names setting key = true.
func ciMark(text, key string, names ...string) string {
	for _, name := range names {
		line := fmt.Sprintf("name = %q\n", name)
		text = strings.ReplaceAll(text, line, line+key+" = true\n")
	}
	return text
}

// ciFiltered is the pipeline of rust (paths src/**), web (paths web/**)
// and always.
func ciFiltered() string {
	return branviltest.Pipeline("rust") + "paths=['src/**']\n" + branviltest.Pipeline("web") + "paths=['web/**']\n" +
		branviltest.Pipeline("always")
}

// ciJSON is v as JSON reads it back, to compare with a response.
func ciJSON(t *testing.T, v any) any {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// ciEqual requires got (a response value) to be want as JSON.
func ciEqual(t *testing.T, got branviltest.J, want any, what string) {
	t.Helper()
	if w := ciJSON(t, want); !reflect.DeepEqual(got.V, w) {
		t.Errorf("%s: %v, not %v", what, got, w)
	}
}

// ciWorld is the world with the CI tests' requests.
type ciWorld struct{ *branviltest.World }

func newCIWorld(t *testing.T) ciWorld { return ciWorld{branviltest.NewWorld(t, nil)} }

// land lands files on main (running CI with runner when there is one) and
// returns the head.
func (w ciWorld) land(branch string, runner *branviltest.Runner, files ...string) string {
	w.T.Helper()
	var fs []branviltest.File
	for i := 0; i < len(files); i += 2 {
		fs = append(fs, branviltest.File{Path: files[i], Content: files[i+1]})
	}
	return w.Land(branch, fs, runner)
}

// job is the API path of the attempt id.
func (w ciWorld) job(id string) string { return w.RepoPath() + "/jobs/" + id }

// openPullOnto opens a pull request of head into base as mira.
func (w ciWorld) openPullOnto(head, base, title string) branviltest.J {
	w.T.Helper()
	return w.Want(http.StatusCreated, "POST", w.RepoPath()+"/pulls", w.Mira,
		map[string]any{"head": head, "base": base, "title": title}).At("pull")
}

// merge merges pull request n as the owner at head onto base.
func (w ciWorld) merge(n uint64, head string, base any) (int, branviltest.J) {
	w.T.Helper()
	status, v := w.Post(w.PullPath(n)+"/merge", w.Owner, map[string]any{"expected_head": head, "expected_base": base})
	return status, branviltest.J{V: v}
}

// retry retries the attempt id as token with body.
func (w ciWorld) retry(id, token string, body any) (int, branviltest.J) {
	w.T.Helper()
	status, v := w.Post(w.job(id)+"/retry", token, body)
	return status, branviltest.J{V: v}
}

// review reviews pull request n at commit as token
// and returns the status (201, or 400 for a refused verdict).
func (w ciWorld) review(n uint64, token, verdict, commit string) int {
	w.T.Helper()
	status, v := w.Post(w.PullPath(n)+"/reviews", token, map[string]any{"verdict": verdict, "commit": commit})
	if status != http.StatusCreated && status != http.StatusBadRequest {
		w.T.Fatalf("%s: %d %v", verdict, status, v)
	}
	return status
}

// pushRef pushes refspec of the work clone to the world's repository.
func (w ciWorld) pushRef(refspec ...string) {
	w.T.Helper()
	for _, r := range refspec {
		w.PushTo(branviltest.Repo, r)
	}
}

func number(p branviltest.J) uint64 { return uint64(p.N("number")) }

func finishOK(t *testing.T, r *branviltest.Runner, c branviltest.J, conclusion string) branviltest.J {
	t.Helper()
	status, v := r.Finish(c, conclusion)
	if status != http.StatusOK {
		t.Fatalf("finish %s: %d %v", conclusion, status, v)
	}
	return v
}

func claimed(t *testing.T, r *branviltest.Runner) branviltest.J {
	t.Helper()
	c := r.Claim()
	if c == nil {
		t.Fatal("no attempt to claim")
	}
	return *c
}

func noClaim(t *testing.T, r *branviltest.Runner, what string) {
	t.Helper()
	if c := r.Claim(); c != nil {
		t.Fatalf("%s: claimed %v", what, *c)
	}
}

func wantStatus(t *testing.T, got, want int, v any, what string) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: %d %v, not %d", what, got, v, want)
	}
}

func TestCIJobListsLiveInThePipelineNotInTheRepositorySettings(t *testing.T) {
	t.Parallel()
	w := newCIWorld(t)
	before := w.OK(w.RepoPath(), w.Owner)
	for _, field := range []string{"post_merge_jobs", "required_checks"} {
		if _, ok := before.V.(map[string]any)[field]; ok {
			t.Errorf("%s in %v", field, before)
		}
		status, body := w.Patch(w.RepoPath(), w.Owner, map[string]any{"revision": before.At("revision").V, field: []string{"slow"}})
		wantStatus(t, status, http.StatusBadRequest, body, field)
	}
	if after := w.OK(w.RepoPath(), w.Owner); !reflect.DeepEqual(after.V, before.V) {
		t.Errorf("%v, not %v", after, before)
	}
}

func TestAHeadCannotSkipItsBasesJobsButDecidesForTheJobsItAdds(t *testing.T) {
	t.Parallel()
	w := newCIWorld(t)
	runner := branviltest.NewRunner(w.World, "post-merge-runner")
	w.land("setup", nil, ".guildbotics-ci.toml", ciMark(branviltest.Pipeline("lint", "release"), "post_merge", "release"))
	runner.Drain("success")
	// The head marks the other way round every job its base has.
	head := w.PushChange("feature", ".guildbotics-ci.toml",
		ciMark(branviltest.Pipeline("lint", "release", "added"), "post_merge", "lint", "added"))
	n := number(w.OpenPull("feature", []any{}))
	lint := runner.NextClaim()
	if lint.S("job", "name") != "lint" || lint.S("sha") != head {
		t.Fatalf("%v", lint)
	}
	finishOK(t, runner, lint, "success")
	report := w.Checks(n)
	for _, job := range []string{"release", "added"} {
		skipped := branviltest.Check(t, report, job)
		if skipped.S("conclusion") != "skipped" || skipped.S("path_skip", "reason") != "post_merge" {
			t.Errorf("%s: %v", job, report)
		}
	}
	if branviltest.Check(t, report, "lint").S("conclusion") != "success" {
		t.Errorf("%v", report)
	}
}

func TestANewCollectionMergeRetiresThePreviousMergeStatus(t *testing.T) {
	t.Parallel()
	w := newCIWorld(t)
	runner := branviltest.NewRunner(w.World, "collection-checks-runner")
	w.land("setup", runner, ".guildbotics-ci.toml", branviltest.RequiredPipeline("rust")+"paths=['src/**']\n")
	runner.Drain("success")
	base := w.PushChange("ticket/10", "src/code.txt", "parent change")
	w.OpenPull("ticket/10", []any{})

	mergeChild := func(branch, base string) (uint64, string) {
		t.Helper()
		head := w.PushChange(branch, "notes.md", branch)
		n := number(w.openPullOnto(branch, "ticket/10", branch))
		status, result := w.merge(n, head, base)
		wantStatus(t, status, 200, result, "merge")
		return n, head
	}
	first, head := mergeChild("ticket/11", base)
	running := runner.NextClaim()
	if running.S("sha") != head {
		t.Fatalf("%v", running)
	}
	if s := w.Checks(first).S("post_merge_checks", "status"); s != "pending" {
		t.Errorf("status: %s", s)
	}
	second, _ := mergeChild("ticket/12", head)

	status, heartbeat := runner.Heartbeat(running)
	wantStatus(t, status, 200, heartbeat, "heartbeat")
	if heartbeat.At("cancel").V != true {
		t.Errorf("%v", heartbeat)
	}
	if stopped := finishOK(t, runner, running, "success"); stopped.S("conclusion") != "cancelled" {
		t.Errorf("%v", stopped)
	}
	old := w.Checks(first)
	if branviltest.Check(t, old.At("post_merge_checks"), "rust").S("conclusion") != "cancelled" || !old.Null("post_merge_checks", "status") {
		t.Errorf("%v", old)
	}
	if s := w.Checks(second).S("post_merge_checks", "status"); s != "pending" {
		t.Errorf("status: %s", s)
	}
	url := w.RepoPath() + "/pulls?state=open&post_merge=active&sort=readiness"
	list := w.OK(url, w.Owner)
	if number(list.At("items", 0)) != second || list.S("items", 0, "post_merge_status") != "pending" {
		t.Errorf("%v", list)
	}
	for _, p := range list.Items("items") {
		if number(p) == first {
			t.Errorf("%d listed: %v", first, list)
		}
	}
	w.Restart()
	if got := w.OK(url, w.Owner); number(got.At("items", 0)) != second {
		t.Errorf("after restart: %v", got)
	}
}

func TestJobAndCheckResponsesIdentifyTheRunnerThatClaimedEachAttempt(t *testing.T) {
	t.Parallel()
	w := newCIWorld(t)
	head := w.PushChange("feature", ".guildbotics-ci.toml", branviltest.Pipeline("test", "lint"))
	unregistered := w.CommitChecks(head)
	if unregistered.At("run_registered").V != false {
		t.Errorf("%v", unregistered)
	}
	ciEqual(t, unregistered.At("checks"), []any{}, "checks")

	n := number(w.OpenPull("feature", []any{}))
	before := w.Checks(n)
	runnerOf := func(j branviltest.J) any {
		v, ok := j.V.(map[string]any)["runner"]
		if !ok {
			return "missing"
		}
		return v
	}
	for _, name := range []string{"test", "lint"} {
		queued := branviltest.Check(t, before, name)
		if queued.S("status") != "queued" || runnerOf(queued) != nil {
			t.Errorf("%v", queued)
		}
		if attempt := w.OK(w.job(queued.S("attempt_id")), w.Mira); runnerOf(attempt) != nil {
			t.Errorf("%v", attempt)
		}
	}

	linux := branviltest.NewRunner(w.World, "linux-runner")
	windows := branviltest.NewRunner(w.World, "windows-runner")
	finished := linux.NextClaim()
	finishOK(t, linux, finished, "success")
	running := windows.NextClaim()
	pullChecks := w.Checks(n)
	commit := w.CommitChecks(head)
	for _, c := range []struct {
		claim          branviltest.J
		runner, status string
	}{{finished, "linux-runner", "completed"}, {running, "windows-runner", "in_progress"}} {
		job := c.claim.S("job", "name")
		projected := branviltest.Check(t, pullChecks, job)
		if projected.S("attempt_id") != c.claim.S("attempt_id") || projected.S("status") != c.status || projected.S("runner") != c.runner {
			t.Errorf("%v", projected)
		}
		if r := branviltest.Check(t, commit, job).S("runner"); r != c.runner {
			t.Errorf("commit check runner %s", r)
		}
		if r := w.OK(w.job(projected.S("attempt_id")), w.Mira).S("runner"); r != c.runner {
			t.Errorf("job runner %s", r)
		}
	}
}

// checkNames are the names of the checks in report.
func checkNames(report branviltest.J) []string {
	var out []string
	for _, c := range report.Items("checks") {
		out = append(out, c.S("name"))
	}
	return out
}

func TestCheckResponsesFollowClaimOrderAndMoveARetryToItsNewPosition(t *testing.T) {
	t.Parallel()
	w := newCIWorld(t)
	repo := w.OK(w.RepoPath(), w.Owner)
	w.Want(200, "PATCH", w.RepoPath(), w.Owner, map[string]any{"revision": repo.At("revision").V, "required_approvals": 1})
	runner := branviltest.NewRunner(w.World, "ordering-runner")
	head := w.PushChange("feature", ".guildbotics-ci.toml", branviltest.Pipeline("z", "a", "m"))
	n := number(w.OpenPull("feature", []any{}))
	before := w.Checks(n)
	if names := checkNames(before); !reflect.DeepEqual(names, []string{"z", "a", "m"}) {
		t.Errorf("%v", names)
	}
	first := runner.NextClaim()
	if before.S("checks", 0, "attempt_id") != first.S("attempt_id") {
		t.Errorf("%v, claimed %v", before, first)
	}
	finishOK(t, runner, first, "success")
	status, retry := w.retry(first.S("attempt_id"), w.Mira, map[string]any{})
	wantStatus(t, status, 200, retry, "retry")
	after := w.Checks(n)
	if names := checkNames(after); !reflect.DeepEqual(names, []string{"a", "m", "z"}) {
		t.Errorf("%v", names)
	}
	if names := checkNames(w.CommitChecks(head)); !reflect.DeepEqual(names, checkNames(after)) {
		t.Errorf("commit: %v", names)
	}
	if next := runner.NextClaim(); after.S("checks", 0, "attempt_id") != next.S("attempt_id") {
		t.Errorf("%v, claimed %v", after, next)
	}
}
