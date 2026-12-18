package branvil_test

import (
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"guildbotics/go/internal/branvil/branviltest"
)

// Retries, the attempts of a job and of a pull request, and archiving.

func TestRetryRoutesOnlyToSelectedRunners(t *testing.T) {
	t.Run("pull request", func(t *testing.T) { checkRetryRouting(t, false) })
	t.Run("main", func(t *testing.T) { checkRetryRouting(t, true) })
}

func checkRetryRouting(t *testing.T, main bool) {
	t.Parallel()
	w := newCIWorld(t)
	first := branviltest.NewRunner(w.World, "runner1")
	second := branviltest.NewRunner(w.World, "runner2")
	third := branviltest.NewRunner(w.World, "runner3")
	noClaim(t, second, "runner2 before any work")
	noClaim(t, third, "runner3 before any work")
	pipeline := branviltest.Pipeline("test")
	var head string
	conclusion := "failure"
	if main {
		head = w.land("setup", nil, ".guildbotics-ci.toml", ciMark(pipeline, "post_merge", "test"))
		conclusion = "success" // A failure on main would queue an automatic retry.
	} else {
		head = w.PushChange("feature", ".guildbotics-ci.toml", pipeline)
		w.OpenPull("feature", []any{})
	}
	a := first.NextClaim()
	if a.S("sha") != head {
		t.Fatalf("%v", a)
	}
	finishOK(t, first, a, conclusion)

	id := a.S("attempt_id")
	ciEqual(t, w.OK(w.job(id), w.Mira).At("retry_runners"), []string{"runner1", "runner2", "runner3"}, "retry_runners")
	for _, selection := range []map[string]any{
		{"runner": "unknown"},
		{"runner": "runner2", "exclude_runners": []string{"RUNNER2"}},
	} {
		status, v := w.retry(id, w.Mira, selection)
		wantStatus(t, status, http.StatusBadRequest, v, "selection")
	}

	status, pinned := w.retry(id, w.Mira, map[string]any{"runner": "runner2"})
	wantStatus(t, status, 200, pinned, "pinned retry")
	if pinned.S("retry_decision", "requested_by") != "mira" || pinned.S("retry_decision", "selection", "runner") != "runner2" {
		t.Errorf("%v", pinned)
	}
	noClaim(t, first, "runner1 for a retry pinned to runner2")
	noClaim(t, third, "runner3 for a retry pinned to runner2")
	b := second.NextClaim()
	if b.S("attempt_id") != pinned.S("id") {
		t.Fatalf("%v, not %v", b, pinned)
	}
	finishOK(t, second, b, conclusion)

	status, excluded := w.retry(b.S("attempt_id"), w.Mira, map[string]any{"exclude_runners": []string{"runner1", "runner2"}})
	wantStatus(t, status, 200, excluded, "excluding retry")
	ciEqual(t, excluded.At("retry_decision", "selection", "exclude_runners"), []string{"runner1", "runner2"}, "exclude_runners")
	noClaim(t, first, "an excluded runner1")
	noClaim(t, second, "an excluded runner2")
	c := third.NextClaim()
	if c.S("attempt_id") != excluded.S("id") {
		t.Fatalf("%v, not %v", c, excluded)
	}
	passed := finishOK(t, third, c, "success")
	if main {
		return
	}
	recovery := map[string]any{"failed_attempt": b.S("attempt_id"), "failed_runner": "runner2", "successful_runner": "runner3"}
	ciEqual(t, passed.At("runner_recovery"), recovery, "finish")
	ciEqual(t, branviltest.Check(t, w.CommitChecks(head), "test").At("runner_recovery"), recovery, "check")
}

func TestAJobsAttemptsListEveryTryOfThatJobOnTheCommit(t *testing.T) {
	t.Parallel()
	w := newCIWorld(t)
	first := branviltest.NewParallelRunner(w.World, "runner1")
	second := branviltest.NewRunner(w.World, "runner2")
	noClaim(t, second, "runner2 before any work")
	w.PushChange("feature", ".guildbotics-ci.toml", branviltest.Pipeline("test", "lint"))
	w.OpenPull("feature", []any{})
	failed, lint := first.NextClaim(), first.NextClaim()
	if failed.S("job", "name") != "test" {
		failed, lint = lint, failed
	}
	finishOK(t, first, failed, "failure")
	finishOK(t, first, lint, "success")
	attempts := func(id string) branviltest.J { return w.OK(w.job(id)+"/attempts", w.Mira) }
	status, retry := w.retry(failed.S("attempt_id"), w.Mira, map[string]any{"runner": "runner2"})
	wantStatus(t, status, 200, retry, "retry")
	queued := attempts(retry.S("id")).At(1)
	if queued.S("status") != "queued" || !queued.Null("runner") || !queued.Null("started_at") {
		t.Errorf("%v", queued)
	}

	rerun := second.NextClaim()
	if rerun.S("attempt_id") != retry.S("id") {
		t.Fatalf("%v, not %v", rerun, retry)
	}
	finishOK(t, second, rerun, "success")
	for _, id := range []string{failed.S("attempt_id"), retry.S("id")} {
		list := attempts(id).Items()
		if len(list) != 2 {
			t.Fatalf("%v", list)
		}
		for i, want := range []struct {
			attempt            branviltest.J
			runner, conclusion string
		}{{failed, "runner1", "failure"}, {rerun, "runner2", "success"}} {
			item, id := list[i], want.attempt.S("attempt_id")
			if item.S("id") != id || item.S("runner") != want.runner || item.S("status") != "completed" ||
				item.S("conclusion") != want.conclusion || item.N("attempt") != float64(i+1) {
				t.Errorf("%d: %v", i, item)
			}
			if item.S("started_at") == "" || item.S("finished_at") == "" || !strings.HasSuffix(item.S("url"), "/jobs/"+id) {
				t.Errorf("%d: %v", i, item)
			}
		}
	}
	lintOnly := attempts(lint.S("attempt_id")).Items()
	if len(lintOnly) != 1 || lintOnly[0].S("id") != lint.S("attempt_id") {
		t.Errorf("%v", lintOnly)
	}
	if status, _ := w.Get(w.job("att_01JAMISSINGATTEMPT00000000")+"/attempts", w.Mira); status != http.StatusNotFound {
		t.Errorf("a missing attempt: %d", status)
	}
}

// pullAttempts are the attempts of pull request n.
func (w ciWorld) pullAttempts(n uint64) branviltest.J {
	w.T.Helper()
	return w.OK(w.PullPath(n)+"/attempts", w.Mira)
}

// shasOf are the commits of attempts.
func shasOf(attempts branviltest.J) []string {
	var out []string
	for _, a := range attempts.Items() {
		out = append(out, a.S("sha"))
	}
	return out
}

func TestAPullsAttemptsListEveryHeadInTheOrderTheyWereQueued(t *testing.T) {
	t.Parallel()
	w := newCIWorld(t)
	runner := branviltest.NewRunner(w.World, "runner1")
	firstHead := w.PushChange("feature", ".guildbotics-ci.toml", branviltest.Pipeline("test"))
	n := number(w.OpenPull("feature", []any{}))
	first := runner.NextClaim()
	finishOK(t, runner, first, "failure")
	secondHead := w.PushChange("feature", "second.txt", "second\n")
	second := runner.NextClaim()
	finishOK(t, runner, second, "success")

	list := w.pullAttempts(n).Items()
	if len(list) != 2 {
		t.Fatalf("%v", list)
	}
	for i, want := range []struct {
		claim           branviltest.J
		sha, conclusion string
	}{{first, firstHead, "failure"}, {second, secondHead, "success"}} {
		item := list[i]
		if item.S("id") != want.claim.S("attempt_id") || item.S("job") != "test" || item.S("sha") != want.sha ||
			item.S("runner") != "runner1" || item.S("conclusion") != want.conclusion {
			t.Errorf("%d: %v", i, item)
		}
		if queued := item.S("created_at"); queued == "" || queued > item.S("started_at") {
			t.Errorf("%d: %v", i, item)
		}
	}
	if list[0].S("created_at") >= list[1].S("created_at") {
		t.Errorf("%v", list)
	}
	if status, _ := w.Get(w.PullPath(999)+"/attempts", w.Mira); status != http.StatusNotFound {
		t.Errorf("a missing pull request: %d", status)
	}
}

func TestAPullsAttemptsKeepAHeadItReplaced(t *testing.T) {
	t.Parallel()
	w := newCIWorld(t)
	runner := branviltest.NewRunner(w.World, "runner1")
	replaced := w.PushChange("feature", ".guildbotics-ci.toml", branviltest.Pipeline("test"))
	n := number(w.OpenPull("feature", []any{}))
	first := runner.NextClaim()
	finishOK(t, runner, first, "failure")
	// Amended: the first head is no longer one of the pull request's commits.
	w.Git("reset", "-q", "--hard", "HEAD~1")
	head := w.PushChange("feature", ".guildbotics-ci.toml", branviltest.Pipeline("test", "lint"))
	commits := w.OK(w.PullPath(n)+"/commits", w.Mira)
	if slices.Contains(shasOf(commits.At("items")), replaced) {
		t.Errorf("%v", commits)
	}
	list := w.pullAttempts(n)
	shas := shasOf(list)
	if len(shas) < 2 || shas[0] != replaced || slices.ContainsFunc(shas[1:], func(s string) bool { return s != head }) {
		t.Errorf("%v", list)
	}
	if list.S(0, "id") != first.S("attempt_id") || list.S(0, "conclusion") != "failure" {
		t.Errorf("%v", list)
	}
}

func TestAClosedPullsAttemptsLeaveOutLaterWorkOnItsBranch(t *testing.T) {
	t.Parallel()
	w := newCIWorld(t)
	runner := branviltest.NewRunner(w.World, "runner1")
	own := w.PushChange("feature", ".guildbotics-ci.toml", branviltest.Pipeline("test"))
	closed := number(w.OpenPull("feature", []any{}))
	finishOK(t, runner, runner.NextClaim(), "success")
	w.Want(200, "POST", w.PullPath(closed)+"/close", w.Mira, map[string]any{})
	// The branch goes on, as another pull request's work.
	later := w.PushChange("feature", "later.txt", "later\n")
	w.OpenPull("feature", []any{})
	second := runner.NextClaim()
	if second.S("sha") != later {
		t.Fatalf("%v", second)
	}
	finishOK(t, runner, second, "success")
	if list := w.pullAttempts(closed); !reflect.DeepEqual(shasOf(list), []string{own}) {
		t.Errorf("%v", list)
	}
}

func TestArchivingARepositoryStopsItsQueuedAndRunningCIWork(t *testing.T) {
	t.Parallel()
	w := newCIWorld(t)
	runner := branviltest.NewRunner(w.World, "runner1")
	w.PushChange("feature", ".guildbotics-ci.toml", branviltest.Pipeline("a", "b"))
	n := number(w.OpenPull("feature", []any{}))
	running := runner.NextClaim()
	repo := w.OK(w.RepoPath(), w.Owner)
	w.Want(200, "PATCH", w.RepoPath(), w.Owner, map[string]any{"revision": repo.At("revision").V, "archived": true})
	status, beat := runner.Heartbeat(running)
	wantStatus(t, status, 200, beat, "heartbeat")
	if beat.At("cancel").V != true {
		t.Errorf("%v", beat)
	}
	noClaim(t, runner, "the queued job still runs")
	queued := map[string]string{"a": "b", "b": "a"}[running.S("job", "name")]
	if report := w.Checks(n); branviltest.Check(t, report, queued).S("conclusion") != "cancelled" {
		t.Errorf("%v", report)
	}
}
