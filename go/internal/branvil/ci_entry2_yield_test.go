package branvil_test

import (
	"reflect"
	"strings"
	"testing"

	bt "guildbotics/go/internal/branvil/branviltest"
)

// The author yielding the running checks of a pull request that waits
// (Rust tests/ci.rs).

func TestAuthorYieldsRunningChecksDeferredByReview(t *testing.T) {
	t.Parallel()
	authorYieldsOnlyDeferredRunningChecks(t, "review")
}

func TestAuthorYieldsRunningChecksDeferredByFailure(t *testing.T) {
	t.Parallel()
	authorYieldsOnlyDeferredRunningChecks(t, "failure")
}

func TestAuthorYieldsRunningChecksDeferredByDraft(t *testing.T) {
	t.Parallel()
	authorYieldsOnlyDeferredRunningChecks(t, "draft")
}

// yieldChecks asks token to yield the running checks of the pull request at
// path.
func yieldChecks(w *bt.World, path, token string) (int, bt.J) {
	w.T.Helper()
	status, v := w.Post(path+"/checks/yield", token, map[string]any{})
	return status, bt.J{V: v}
}

// requestChanges requires approvals of the repository and has rowan
// request changes on head of the pull request at path.
func requestChanges(w *bt.World, path, head, body string) {
	w.T.Helper()
	repo := w.OK(w.RepoPath(), w.Owner)
	w.Want(200, "PATCH", w.RepoPath(), w.Owner, map[string]any{"revision": repo.At("revision").V, "required_approvals": 1})
	w.Want(201, "POST", path+"/reviews", w.Rowan, map[string]any{"verdict": "request_changes", "body": body, "commit": head})
}

func authorYieldsOnlyDeferredRunningChecks(t *testing.T, reason string) {
	w := bt.NewWorld(t, nil)
	runner := bt.NewRunner(w, "yield-runner")
	pipeline := bt.Pipeline("test", "lint", "wait")
	if reason == "failure" {
		pipeline = bt.RequiredPipeline("test", "lint", "wait")
	}
	w.Land("setup", []bt.File{{Path: ciPipelineFile, Content: pipeline}}, nil)
	runner.Drain("success")
	head := w.PushChange("feature", "change.txt", "change")
	n := numberOf(w.OpenPull("feature", []any{}))
	path := w.PullPath(n)
	first, running := runner.Claim(), runner.Claim()
	if first == nil || running == nil || running.S("sha") != head {
		t.Fatalf("claims: %v %v", first, running)
	}
	// A normal head is untouched, even while its checks are running.
	if _, result := yieldChecks(w, path, w.Mira); !reflect.DeepEqual(result.At("yielded").V, []any{}) {
		t.Errorf("yield: %v", result)
	}
	for _, token := range []string{w.Rowan, w.Owner} {
		if status, _ := yieldChecks(w, path, token); status != 403 {
			t.Errorf("a yield by another member: %d", status)
		}
	}
	conclusion := "success"
	if reason == "failure" {
		conclusion = "failure"
	}
	if status, _ := runner.Finish(*first, conclusion); status != 200 {
		t.Fatalf("finish: %d", status)
	}
	switch reason {
	case "draft":
		current := w.OK(path, w.Mira)
		w.Want(200, "PATCH", path, w.Mira, map[string]any{"revision": current.At("revision").V, "draft": true})
	case "review":
		requestChanges(w, path, head, "Please fix")
	}
	before := w.Checks(n)
	var queued bt.J
	for _, c := range before.Items("checks") {
		if c.S("status") == "queued" {
			queued = c
			break
		}
	}
	status, result := yieldChecks(w, path, w.Mira)
	if status != 200 || result.S("head") != head || len(result.Items("yielded")) != 1 {
		t.Fatalf("yield: %d %v", status, result)
	}
	next := result.At("yielded", 0)
	if next.S("status") != "queued" || next.N("attempt") != 2 || next.B("cancel_requested") {
		t.Errorf("yielded: %v", next)
	}
	job := running.S("job", "name")
	report := w.Checks(n)
	if check := bt.Check(t, report, job); check.S("status") != "queued" || !check.Null("conclusion") || !strings.Contains(check.S("details"), "Deferred") {
		t.Errorf("%s: %v", job, check)
	}
	if check := bt.Check(t, report, queued.S("name")); !reflect.DeepEqual(check.V, queued.V) {
		t.Errorf("the queued check changed: %v, before %v", check, queued)
	}
	if _, result := yieldChecks(w, path, w.Mira); !reflect.DeepEqual(result.At("yielded").V, []any{}) {
		t.Errorf("a second yield: %v", result)
	}
	if old := w.Job(running.S("attempt_id")); !old.B("cancel_requested") || !strings.HasPrefix(old.S("details"), "Yielded: mira") {
		t.Errorf("the yielded attempt: %v", old)
	}
	if status, finished := runner.Finish(*running, "failure"); status != 200 || finished.S("conclusion") != "cancelled" {
		t.Errorf("finish: %d %v", status, finished)
	}
	if check := bt.Check(t, w.Checks(n), job); check.S("status") != "queued" {
		t.Errorf("%s: %v", job, check)
	}
	if reason == "review" {
		w.Want(201, "POST", path+"/comments", w.Mira, map[string]any{"body": "Explained"})
		replacement := runner.Claim()
		if replacement == nil || replacement.S("attempt_id") != next.S("id") {
			t.Fatalf("replacement: %v, not %v", replacement, next)
		}
		if status, _ := runner.Finish(*replacement, "success"); status != 200 {
			t.Errorf("finish: %d", status)
		}
	} else {
		w.PushChange("feature", "change.txt", "next")
		if view := w.Job(next.S("id")); view.S("conclusion") != "cancelled" {
			t.Errorf("the yielded check after a push: %v", view)
		}
	}
}

// yieldNoop is a pull request of head whose author was asked for changes;
// with a pipeline its checks run.
type yieldNoop struct {
	t          *testing.T
	w          *bt.World
	runner     *bt.Runner
	head, path string
}

func newYieldNoop(t *testing.T, withPipeline bool) *yieldNoop {
	w := bt.NewWorld(t, nil)
	runner := bt.NewRunner(w, "yield-noop")
	if withPipeline {
		w.Land("setup", []bt.File{{Path: ciPipelineFile, Content: bt.Pipeline("test")}}, nil)
		runner.Drain("success")
	}
	head := w.PushChange("feature", "change.txt", "change")
	path := w.PullPath(numberOf(w.OpenPull("feature", []any{})))
	requestChanges(w, path, head, "Change")
	return &yieldNoop{t: t, w: w, runner: runner, head: head, path: path}
}

func (f *yieldNoop) wantEmptyYield() {
	f.t.Helper()
	status, result := yieldChecks(f.w, f.path, f.w.Mira)
	if status != 200 || result.At("head").V != f.head || !reflect.DeepEqual(result.At("yielded").V, []any{}) {
		f.t.Errorf("yield: %d %v", status, result)
	}
}

func (f *yieldNoop) wantRunningCheckUntouched() {
	f.t.Helper()
	running := f.runner.NextClaim()
	if running.S("sha") != f.head {
		f.t.Errorf("claimed %v", running)
	}
	f.wantEmptyYield()
	if job := f.w.Job(running.S("attempt_id")); job.B("cancel_requested") || job.S("status") != "in_progress" {
		f.t.Errorf("job: %v", job)
	}
}

// A yield does nothing for a closed, protected, approved, outdated or
// answered head, a head another pull request still needs, or a head
// without a run.
func TestYieldNoopsForClosedProtectedApprovedOutdatedAndAnsweredHeads(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(f *yieldNoop){
		"closed": func(f *yieldNoop) { f.w.Want(200, "POST", f.path+"/close", f.w.Mira, map[string]any{}) },
		"protected": func(f *yieldNoop) {
			repo := f.w.OK(f.w.RepoPath(), f.w.Owner)
			f.w.Want(200, "PATCH", f.w.RepoPath(), f.w.Owner, map[string]any{"revision": repo.At("revision").V, "protected_branches": []string{"feature"}})
		},
		// An approval can meet the threshold while another review still
		// requests changes.
		"approved": func(f *yieldNoop) {
			f.w.Want(201, "POST", f.path+"/reviews", f.w.Owner, map[string]any{"verdict": "approve", "commit": f.head})
		},
		"outdated": func(f *yieldNoop) { f.head = f.w.PushChange("feature", "change.txt", "next") },
		"answered": func(f *yieldNoop) {
			f.w.Want(201, "POST", f.path+"/comments", f.w.Mira, map[string]any{"body": "Explained"})
		},
		// Both pulls share a head. The other pull still needs this check.
		"other_pull": func(f *yieldNoop) {
			f.w.PushTo(bt.Repo, "HEAD:refs/heads/other")
			if other := f.w.OpenPull("other", []any{}); other.S("head_sha") != f.head {
				f.t.Errorf("other pull: %v", other)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newYieldNoop(t, true)
			change(f)
			f.wantRunningCheckUntouched()
		})
	}
	t.Run("missing_run", func(t *testing.T) {
		t.Parallel()
		// The head has no configured jobs. Deleting it also leaves no run
		// for the pull's current head, which must still be a successful
		// no-op.
		f := newYieldNoop(t, false)
		if c := f.runner.Claim(); c != nil {
			t.Errorf("claimed %v", c)
		}
		f.wantEmptyYield()
		f.w.PushTo(bt.Repo, ":refs/heads/feature")
		f.head = ""
		f.wantEmptyYield()
	})
}
