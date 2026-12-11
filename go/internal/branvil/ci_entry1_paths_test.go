package branvil_test

import (
	"reflect"
	"slices"
	"testing"

	"guildbotics/go/internal/branvil/branviltest"
)

// The selection of jobs by paths (Rust tests/ci.rs).

func TestPathsProtectedNonDefaultTipNeedsAPullButThenRunsAllJobs(t *testing.T) {
	t.Parallel()
	w := newCIWorld(t)
	runner := branviltest.NewRunner(w.World, "paths-runner")
	w.land("setup", nil, ".guildbotics-ci.toml", ciFiltered())
	runner.Drain("success")
	head := w.PushChange("release", "notes.md", "notes\n")
	repo := w.OK(w.RepoPath(), w.Owner)
	w.Want(200, "PATCH", w.RepoPath(), w.Owner, map[string]any{"revision": repo.At("revision").V, "protected_branches": []string{"release"}})
	w.Restart()
	runner = branviltest.NewRunner(w.World, "paths-runner-after-restart")
	if report := w.CommitChecks(head); report.At("run_registered").V != false {
		t.Errorf("%v", report)
	}
	noClaim(t, runner, "a protected tip without a pull request")

	report := w.Checks(number(w.OpenPull("release", []any{})))
	for _, name := range []string{"rust", "web", "always"} {
		if c := branviltest.Check(t, report, name); c.S("status") != "queued" || !c.Null("path_skip") {
			t.Errorf("%s: %v", name, report)
		}
	}
	if n := runner.Drain("success"); n != 3 {
		t.Errorf("%d jobs ran", n)
	}
}

// hasBlocker is whether pull request n has the landing blocker code.
func (w ciWorld) hasBlocker(n uint64, code string) bool {
	w.T.Helper()
	return w.Blocker(n, code) != nil
}

func TestPathsEmptyTreeChangesLeaveAsAlreadyInBase(t *testing.T) {
	t.Parallel()
	w := newCIWorld(t)
	runner := branviltest.NewRunner(w.World, "paths-runner")
	w.land("setup", nil, ".guildbotics-ci.toml", branviltest.MarkRequired(ciFiltered(), "rust", "web", "always"))
	runner.Drain("success")
	w.Git("checkout", "-qb", "empty")
	w.Git("commit", "--allow-empty", "-qm", "same tree")
	w.PushTo(branviltest.Repo, "empty")
	n := number(w.OpenPull("empty", []any{}))
	if c := branviltest.Check(t, w.Checks(n), "rust"); c.S("conclusion") != "skipped" {
		t.Errorf("%v", c)
	}
	c := claimed(t, runner)
	if c.S("job", "name") != "always" {
		t.Fatalf("%v", c)
	}
	finishOK(t, runner, c, "success")
	branviltest.Eventually(t, "a no-op gate leaves the queue", func() bool { return w.hasBlocker(n, "already_in_base") })
	noClaim(t, runner, "a no-op gate")
}

func TestPathsMatchGitGlobsAndAPipelineChangeDisablesSelection(t *testing.T) {
	t.Parallel()
	w := newCIWorld(t)
	runner := branviltest.NewRunner(w.World, "paths-runner")
	w.land("setup", nil, ".guildbotics-ci.toml", ciFiltered(), "src/nested/a.rs", "before\n")
	runner.Drain("success")
	w.PushChange("rust", "src/nested/a.rs", "changed\n")
	n := number(w.OpenPull("rust", []any{}))
	report := w.Checks(n)
	if branviltest.Check(t, report, "rust").S("status") != "queued" || branviltest.Check(t, report, "web").S("conclusion") != "skipped" {
		t.Errorf("%v", report)
	}
	w.Git("mv", "src/nested/a.rs", "renamed.txt")
	w.Git("commit", "-qm", "rename source out of filter")
	w.PushTo(branviltest.Repo, "rust")
	report = w.Checks(n)
	if branviltest.Check(t, report, "rust").S("status") != "queued" {
		t.Errorf("the deleted side of a rename still matches: %v", report)
	}
	if branviltest.Check(t, report, "web").S("conclusion") != "skipped" {
		t.Errorf("%v", report)
	}
	w.SyncMain()
	w.PushChange("pipeline-change", ".guildbotics-ci.toml", ciFiltered()+"\n# changed")
	report = w.Checks(number(w.OpenPull("pipeline-change", []any{})))
	for _, name := range []string{"rust", "web", "always"} {
		if branviltest.Check(t, report, name).S("status") != "queued" {
			t.Errorf("%s: %v", name, report)
		}
	}
}

func TestPathsRetryActuallyExecutesASkippedJob(t *testing.T) {
	t.Parallel()
	w := newCIWorld(t)
	runner := branviltest.NewRunner(w.World, "paths-runner")
	w.land("setup", nil, ".guildbotics-ci.toml", branviltest.MarkRequired(ciFiltered(), "always"))
	runner.Drain("success")
	head := w.PushChange("docs", "notes.md", "notes\n")
	report := w.Checks(number(w.OpenPull("docs", []any{})))
	status, retry := w.retry(branviltest.Check(t, report, "rust").S("attempt_id"), w.Owner, map[string]any{})
	wantStatus(t, status, 200, retry, "retry")
	if !retry.Null("path_skip") {
		t.Errorf("%v", retry)
	}
	var seen []string
	for c := runner.Claim(); c != nil; c = runner.Claim() {
		if c.S("sha") == head {
			if c.S("job", "name") == "rust" && !c.Null("reuse") {
				t.Errorf("%v", *c)
			}
			seen = append(seen, c.S("job", "name"))
		}
		finishOK(t, runner, *c, "success")
	}
	slices.Sort(seen)
	if !slices.Equal(seen, []string{"always", "rust"}) {
		t.Errorf("%v", seen)
	}
}

// withoutDetailsURL are report's checks without their details_url, which
// names the server's port.
func withoutDetailsURL(report branviltest.J) []any {
	var out []any
	for _, c := range report.Items("checks") {
		m := map[string]any{}
		for k, v := range c.V.(map[string]any) {
			if k != "details_url" {
				m[k] = v
			}
		}
		out = append(out, m)
	}
	return out
}

func TestPathsReselectForAnotherPRAndRefOfTheSameSHAAndRemainStableOnRestart(t *testing.T) {
	t.Parallel()
	w := newCIWorld(t)
	runner := branviltest.NewRunner(w.World, "paths-runner")
	older := w.land("setup", nil, ".guildbotics-ci.toml", branviltest.MarkRequired(ciFiltered(), "always"), "src/a.rs", "before\n")
	runner.Drain("success")
	w.land("advance", runner, "src/a.rs", "after\n")
	runner.Drain("success")
	head := w.PushChange("docs", "notes.md", "notes\n")
	p := w.OpenPull("docs", []any{})
	n := number(p)
	if c := branviltest.Check(t, w.Checks(n), "rust"); c.S("conclusion") != "skipped" {
		t.Errorf("%v", c)
	}
	w.Git("branch", "older", older)
	w.Git("branch", "alias", head)
	w.pushRef("older", "alias")
	w.openPullOnto("alias", "older", "Same head, older base")
	before := w.Checks(n)
	if rust := branviltest.Check(t, before, "rust"); rust.S("status") != "queued" || rust.N("attempt") != 2 {
		t.Errorf("%v", rust)
	}
	if bases := branviltest.Check(t, before, "web").Items("path_skip", "bases"); len(bases) != 2 {
		t.Errorf("%v", bases)
	}
	w.Restart()
	if after := withoutDetailsURL(w.Checks(n)); !reflect.DeepEqual(after, withoutDetailsURL(before)) {
		t.Errorf("reconcile does not recreate skipped attempts: %v, not %v", after, withoutDetailsURL(before))
	}
	if c := branviltest.Check(t, w.CommitChecks(head), "rust"); c.S("status") != "queued" {
		t.Errorf("%v", c)
	}
	w.Git("update-ref", "refs/heads/older", p.S("base_sha"))
	w.pushRef("older")
	w.Restart()
	branviltest.Eventually(t, "reconcile observes the changed base tip", func() bool {
		return branviltest.Check(t, w.Checks(n), "web").S("path_skip", "bases", 1, "base_sha") == p.S("base_sha")
	})
	web := branviltest.Check(t, w.Checks(n), "web")
	if web.S("path_skip", "bases", 1, "base_sha") != p.S("base_sha") {
		t.Errorf("unchanged PR ids still reselect when a base tip moves: %v", web)
	}
	if web.N("attempt") != 3 {
		t.Errorf("%v", web)
	}
}
