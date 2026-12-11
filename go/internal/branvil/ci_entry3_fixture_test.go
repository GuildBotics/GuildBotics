package branvil_test

import (
	"net/http"
	"testing"

	"guildbotics/go/internal/branvil/branviltest"
)

// The checks the tests drive: each head's result is its own, a merge uses
// the real heads, and a failed check is retried on the same head. Rust's
// fixture registers and finishes them in the store; here the scripted
// runner concludes them over the runner API.

// checkPipelineOnMain lands the one-job pipeline on main and returns main.
func checkPipelineOnMain(w *branviltest.World) string {
	w.T.Helper()
	return w.Land("pipeline", []branviltest.File{{Path: ".guildbotics-ci.toml", Content: imagePipeline}}, nil)
}

// conclude claims head's attempt and finishes it with conclusion; "" leaves
// it queued.
func conclude(t *testing.T, runner *branviltest.Runner, head, conclusion string) {
	t.Helper()
	if conclusion == "" {
		return
	}
	if status, v := runner.Finish(runner.ClaimHead(head), conclusion); status != http.StatusOK {
		t.Fatalf("finish: %d %v", status, v)
	}
}

func TestPreparingOneHeadsResultKeepsOtherHeadsPending(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	runner := branviltest.NewRunner(w, "runner1")
	base := checkPipelineOnMain(w)
	numbers := map[string]uint64{}
	// The concluded head first: the runner takes queued work in order.
	for _, c := range []struct{ branch, conclusion string }{{"success", "success"}, {"pending", ""}} {
		w.Git("checkout", "-q", base)
		head := w.PushChange(c.branch, c.branch, c.branch)
		numbers[c.branch] = uint64(w.OpenPull(c.branch, []any{}).N("number"))
		conclude(t, runner, head, c.conclusion)
	}
	pending := w.Checks(numbers["pending"]).At("checks", 0)
	success := w.Checks(numbers["success"]).At("checks", 0)
	if pending.S("status") != "queued" || !pending.Null("conclusion") {
		t.Errorf("pending %v", pending)
	}
	if success.S("status") != "completed" || success.S("conclusion") != "success" {
		t.Errorf("success %v", success)
	}
}

func TestChecksAndMergeUseRealHeadsAndQueueStates(t *testing.T) {
	t.Parallel()
	for _, conclusion := range []string{"success", "failure", ""} {
		t.Run(map[string]string{"": "queued"}[conclusion]+conclusion, func(t *testing.T) {
			t.Parallel()
			checksAndMerge(t, conclusion)
		})
	}
}

// checksAndMerge opens a pull request closing a ticket, concludes its check
// with conclusion ("" leaves it queued), and merges it after a success.
func checksAndMerge(t *testing.T, conclusion string) {
	w := branviltest.NewWorld(t, nil)
	runner := branviltest.NewRunner(w, "runner1")
	tickets := w.RepoPath() + "/tickets"
	ticket := w.Want(http.StatusCreated, "POST", tickets, w.Owner, map[string]any{"title": "Work"})
	w.Want(http.StatusOK, "PUT", tickets+"/"+ticket.S("key")+"/assignee", w.Owner, map[string]any{"name": "mira"})
	w.Want(http.StatusOK, "PUT", tickets+"/"+ticket.S("key")+"/board", w.Owner, map[string]any{"lane": "ready"})
	base := checkPipelineOnMain(w)
	head := w.PushChange("feature", "feature.txt", "feature")
	p := w.OpenPull("feature", []any{map[string]any{"url": ticket.S("url"), "closes": true}})
	n := uint64(p.N("number"))
	conclude(t, runner, head, conclusion)
	checks := w.Checks(n)
	status := map[bool]string{true: "completed", false: "queued"}[conclusion != ""]
	if checks.S("head_sha") != head || len(checks.Items("checks")) != 1 || checks.S("checks", 0, "status") != status ||
		checks.S("checks", 0, "conclusion") != conclusion {
		t.Errorf("%q: checks %v", conclusion, checks)
	}
	if conclusion != "success" {
		return
	}
	w.Want(http.StatusOK, "POST", pullAt(w, n)+"/merge", w.Owner, map[string]any{"expected_head": head, "expected_base": base})
	if !w.OK(pullAt(w, n), w.Owner).B("merged") {
		t.Error("not merged")
	}
	if state := w.OK(tickets+"/"+ticket.S("key"), w.Owner).S("state"); state != "closed" {
		t.Errorf("ticket %s", state)
	}
	if sha := w.OK(w.RepoPath()+"/branches/main", w.Owner).S("sha"); sha != head {
		t.Errorf("main %s, not %s", sha, head)
	}
}

func TestAFailedCheckCanBeRetriedOnTheSameHead(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	runner := branviltest.NewRunner(w, "runner1")
	checkPipelineOnMain(w)
	head := w.PushChange("feature", "feature.txt", "feature")
	n := uint64(w.OpenPull("feature", []any{}).N("number"))
	for _, conclusion := range []string{"", "failure", "success"} {
		if conclusion == "success" {
			id := w.Checks(n).S("checks", 0, "attempt_id")
			w.Want(http.StatusOK, "POST", w.RepoPath()+"/jobs/"+id+"/retry", w.Mira, map[string]any{})
		}
		conclude(t, runner, head, conclusion)
		checks := w.Checks(n)
		if checks.S("head_sha") != head || checks.S("checks", 0, "conclusion") != conclusion {
			t.Errorf("%q: checks %v", conclusion, checks)
		}
	}
}
