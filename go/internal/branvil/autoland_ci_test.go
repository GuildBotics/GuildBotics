package branvil_test

import (
	"net/http"
	"testing"

	"guildbotics/go/internal/branvil/branviltest"
)

// Automatic landing of pull requests whose base requires checks.

// mergedPull waits until pull request n is merged.
func mergedPull(w *branviltest.World, n int) {
	w.T.Helper()
	branviltest.Eventually(w.T, "merged", func() bool { return w.OK(landPath(w, n), w.Owner).B("merged") })
}

func TestAPullRequestMergesItselfOnceApprovedAndItsRequiredCheckSucceeded(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	runner := branviltest.NewRunner(w, "runner1")
	w.Land("setup", []branviltest.File{{Path: ".guildbotics-ci.toml", Content: branviltest.RequiredPipeline("test")}}, runner)
	repoSettings(w, map[string]any{"auto_land": true, "required_approvals": 1})
	approve := func(n int, head string) {
		t.Helper()
		w.Want(http.StatusCreated, "POST", landPath(w, n)+"/reviews", w.Rowan, map[string]any{"verdict": "approve", "commit": head})
	}
	open := func(n int) {
		t.Helper()
		if state := w.OK(landPath(w, n), w.Owner).S("state"); state != "open" {
			t.Errorf("!%d is %s", n, state)
		}
	}

	// The approval first, then the check.
	head := w.PushChange("one", "one.txt", "1\n")
	n := int(w.OpenPull("one", []any{}).N("number"))
	approve(n, head)
	// `test` has not run, so nothing can land.
	open(n)
	if runner.Drain("success") < 1 {
		t.Fatal("no job ran")
	}
	mergedPull(w, n)
	if got := w.OK(landPath(w, n), w.Owner).S("merge_sha"); got != head {
		t.Errorf("merge_sha %s, want %s", got, head)
	}

	// The check first, then the approval.
	w.SyncMain()
	head = w.PushChange("two", "two.txt", "2\n")
	n = int(w.OpenPull("two", []any{}).N("number"))
	if runner.Drain("success") < 1 {
		t.Fatal("no job ran")
	}
	// 0 of 1 approvals, so nothing can land.
	open(n)
	approve(n, head)
	mergedPull(w, n)
}

func TestAHeadBehindItsBaseLandsThroughAGateWithoutChangingItsHead(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	repoSettings(w, map[string]any{"auto_land": true})
	head := w.PushChange("b", "b.txt", "b\n")
	w.Git("checkout", "-q", "main")
	base := w.PushChange("a", "a.txt", "a\n")
	mergedPull(w, int(w.OpenPull("a", []any{}).N("number")))
	n := int(w.OpenPull("b", []any{}).N("number"))
	mergedPull(w, n)
	p := w.OK(landPath(w, n), w.Owner)
	if p.S("head_sha") != head || p.S("merge_sha") == head || p.S("landing", "gate") == p.S("merge_sha") {
		t.Errorf("landed %v", p)
	}
	w.SyncMain()
	if got := w.Git("rev-parse", "main^1"); got != base {
		t.Errorf("first parent %s, want %s", got, base)
	}
	if got := w.Git("rev-parse", "main^2"); got != head {
		t.Errorf("second parent %s, want %s", got, head)
	}
}
