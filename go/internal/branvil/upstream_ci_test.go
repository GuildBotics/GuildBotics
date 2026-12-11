package branvil_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	bt "guildbotics/go/internal/branvil/branviltest"
)

// A pull request goes to GitHub only once its required checks succeeded;
// later heads are forwarded while their checks run, and a merge on GitHub
// right after they succeeded keeps them as the merge's checks.
func TestAPullRequestIsPublishedOnlyOnceItsRequiredChecksSucceed(t *testing.T) {
	t.Parallel()
	gh := bt.NewGitHub(t)
	w := bt.NewWorld(t, gh.Configure)
	// main requires `test` before it follows GitHub, which then has it too.
	w.Land("require-test", []bt.File{{Path: ciPipelineFile, Content: bt.RequiredPipeline("test")}}, nil)
	gh.Seed(w)
	gh.Account(fixtureReader, "alice-gh")
	gh.Account(fixtureWriter, "mira-bot")
	configureUpstream(w)
	w.Want(http.StatusOK, "PUT", "/members/mira/accounts/github", w.Owner, map[string]string{"token": fixtureWriter})
	runner := bt.NewRunner(w, "publish-runner")
	hostBranch := func() string { return gh.RepoGit("for-each-ref", "--format=%(objectname)", "refs/heads/feat") }

	w.PushChange("feat", "f.txt", "one\n")
	p := w.OpenPull("feat", []any{})
	path := landPath(w, int(p.N("number")))
	// `test` has not run, so it did not succeed: nothing goes out.
	status, out := w.Call("POST", path+"/publish", w.Owner, mergeInputFor(p))
	bt.WantError(t, status, out, http.StatusConflict, "not_mergeable", "publishing before the check")
	if message := (bt.J{V: out}).S("error", "message"); !strings.Contains(message, "test") {
		t.Errorf("the refusal names no check: %s", message)
	}
	if hostBranch() != "" || gh.Creates() != 0 {
		t.Fatal("a head went to GitHub before its check succeeded")
	}

	// Once it succeeded, the same head is published.
	if runner.Drain("success") < 1 {
		t.Fatal("no check ran")
	}
	// The author's account on the host is named only when it is missing.
	if codes := landingCodes(w.OK(path, w.Owner).Items("landing", "met")); slices.Contains(codes, "publish_requirements") {
		t.Errorf("the conditions met name the author's account: %v", codes)
	}
	w.Want(http.StatusOK, "POST", path+"/publish", w.Owner, mergeInputFor(p))
	if hostBranch() == "" || gh.Creates() != 1 {
		t.Fatal("the head was not published")
	}

	// The poller forwards later revisions while the local check is pending.
	fixed := w.PushChange("feat", "f.txt", "two\n")
	w.Want(http.StatusOK, "POST", w.RepoPath()+"/upstream/refresh", w.Mira, nil)
	if got := hostBranch(); got != fixed {
		t.Fatalf("GitHub has %s, not the forwarded %s", got, fixed)
	}
	forwarded := w.OK(path+"/checks", w.Mira).Items("checks")
	i := slices.IndexFunc(forwarded, func(c bt.J) bool { return c.S("name") == "test" })
	if i < 0 || forwarded[i].S("status") != "queued" {
		t.Fatalf("the forwarded head's check: %v", forwarded)
	}
	attempt := forwarded[i]

	// GitHub can merge right after the check succeeded, before the next poll.
	if n := runner.Drain("success"); n != 1 {
		t.Fatalf("%d checks ran", n)
	}
	merged := gh.RepoGit("commit-tree", gh.RepoGit("rev-parse", fixed+"^{tree}"), "-p", "refs/heads/main", "-m", "squashed")
	gh.SetPull("head", map[string]string{"sha": fixed})
	gh.SetPull("merged", true)
	gh.SetPull("state", "closed")
	gh.SetPull("merge_commit_sha", merged)
	gh.RepoGit("update-ref", "refs/heads/main", merged)
	w.Want(http.StatusOK, "POST", w.RepoPath()+"/upstream/refresh", w.Mira, nil)
	want, err := json.Marshal(map[string]any{
		"source": "upstream_merge", "required_checks": "passed", "head_sha": fixed, "base_sha": p.S("base_sha"),
		"checks": []any{map[string]any{"name": "test", "status": "completed", "conclusion": "success",
			"attempt_id": attempt.S("attempt_id"), "attempt": attempt.N("attempt")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := w.OK(path+"/checks", w.Mira).At("merge_checks"); !bt.Same(got, string(want)) {
		t.Errorf("merge checks %v, want %s", got, want)
	}
}

func TestAnImportedFastForwardKeepsPRAttemptsBeforeMainVerification(t *testing.T) {
	t.Parallel()
	gh := bt.NewGitHub(t)
	w := bt.NewWorld(t, gh.Configure)
	pipeline := bt.RequiredPipeline("rust") + "paths = ['src/**']\n"
	base := w.Land("require-rust", []bt.File{{Path: ciPipelineFile, Content: pipeline}}, nil)
	runner := bt.NewRunner(w, "publish-runner")
	finishAs(runner, t, runner.ClaimHead(base), "success")
	awaitVerification(w, base, "passed")
	gh.Seed(w)
	gh.Account(fixtureReader, "alice-gh")
	gh.Account(fixtureWriter, "mira-bot")
	configureUpstream(w)
	w.Want(200, "PUT", "/members/mira/accounts/github", w.Owner, map[string]string{"token": fixtureWriter})
	w.PushChange("feat", "notes.md", "original")
	p := w.OpenPull("feat", []any{})
	n := numberOf(p)
	path := w.PullPath(n)
	w.Want(200, "POST", path+"/publish", w.Owner, mergeInputFor(p))
	fixed := w.PushChange("feat", "notes.md", "revised")
	refreshGitHub(w)
	old := bt.Check(t, w.Checks(n), "rust")
	if old.S("conclusion") != "skipped" || old.S("path_skip", "reason") != "paths" {
		t.Fatalf("head check: %v", old)
	}

	gh.RepoGit("update-ref", "refs/heads/main", fixed)
	refreshGitHub(w)
	verification := runner.ClaimHead(fixed)
	if verification.S("job", "name") != "rust" {
		t.Fatalf("verification: %v", verification)
	}
	finishAs(runner, t, verification, "success")
	awaitVerification(w, fixed, "passed")
	gh.SetPull("head", map[string]string{"sha": fixed})
	gh.SetPull("merged", true)
	gh.SetPull("state", "closed")
	gh.SetPull("merge_commit_sha", fixed)
	refreshGitHub(w)
	report := w.Checks(n)
	if report.S("merge_checks", "source") != "upstream_merge" || report.S("merge_checks", "required_checks") != "passed" ||
		report.S("merge_checks", "checks", 0, "attempt_id") != old.S("attempt_id") ||
		report.S("merge_checks", "checks", 0, "conclusion") != "skipped" {
		t.Fatalf("the merge lost its original head checks: %v", report)
	}
	if report.S("post_merge_checks", "sha") != fixed || report.S("post_merge_checks", "branch") != "main" ||
		report.S("post_merge_checks", "checks", 0, "attempt_id") != verification.S("attempt_id") ||
		report.S("post_merge_checks", "checks", 0, "conclusion") != "success" {
		t.Fatalf("post-merge verification: %v", report)
	}
}

func TestHeldHostPullsKeepSendingHeadsAndReleaseUnpublishedWork(t *testing.T) {
	t.Parallel()
	w, gh := githubAutoland(t, nil)
	runners := []*bt.Runner{bt.NewRunner(w, "hold-host-runner"), bt.NewRunner(w, "hold-host-spare")}
	if err := os.WriteFile(filepath.Join(w.Work, ciPipelineFile), []byte(bt.Pipeline("verify")), 0o600); err != nil {
		t.Fatal(err)
	}
	w.Git("add", ciPipelineFile)
	w.Git("commit", "-qm", "main verification")
	main := w.Git("rev-parse", "HEAD")
	gh.RepoGit("fetch", "-q", w.Work, "main")
	gh.RepoGit("update-ref", "refs/heads/main", main)
	refreshGitHub(w)
	var failed bt.J
	for i := range 4 {
		runner := runners[i%2]
		failed = runner.ClaimHead(main)
		finishAs(runner, t, failed, "failure")
	}
	awaitVerification(w, main, "failed")
	var repairURL string
	bt.Eventually(t, "main repair", func() bool {
		repairURL = w.OK(w.RepoPath()+"/verification", w.Owner).S("repair", "url")
		return repairURL != ""
	})
	first := w.PushChange("published", "published.txt", "first")
	published := w.OpenPull("published", []any{})
	finishAs(runners[0], t, runners[0].ClaimHead(first), "success")
	setRepoAutoland(w, w.RepoPath(), true)
	bt.Eventually(t, "publication while hold is disabled", func() bool { return gh.Creates() == 1 })
	repo := w.OK(w.RepoPath(), w.Owner)
	w.Want(200, "PATCH", w.RepoPath(), w.Owner, map[string]any{"revision": repo.N("revision"), "hold_while_failing": true})
	n := numberOf(published)
	if v := w.OK(w.PullPath(n), w.Owner); v.S("landing", "next") != "conditions" || v.Null("landing", "host_url") ||
		w.Blocker(n, "held") == nil {
		t.Fatalf("published pull was not held: %v", v)
	}
	head := w.PushChange("published", "published.txt", "second")
	finishAs(runners[0], t, runners[0].ClaimHead(head), "success")
	refreshGitHub(w)
	if got := gh.RepoGit("rev-parse", "refs/heads/published"); got != head {
		t.Fatalf("held PR did not forward %s, got %s", head, got)
	}
	w.Git("checkout", "-q", "main")
	unpublished := w.PushChange("unpublished", "unpublished.txt", "waiting")
	waiting := w.OpenPull("unpublished", []any{})
	finishAs(runners[0], t, runners[0].ClaimHead(unpublished), "success")
	if w.Blocker(numberOf(waiting), "held") == nil || gh.Creates() != 1 {
		t.Fatal("a new pull published during hold")
	}
	w.Git("checkout", "-q", "main")
	fix := w.PushChange("repair", "repair.txt", "fix")
	w.OpenPull("repair", []any{map[string]any{"url": repairURL, "closes": false}})
	finishAs(runners[0], t, runners[0].ClaimHead(fix), "success")
	bt.Eventually(t, "repair publication while main fails", func() bool { return gh.Creates() == 2 })
	w.Want(200, "POST", w.RepoPath()+"/jobs/"+failed.S("attempt_id")+"/retry", w.Owner, map[string]any{})
	finishAs(runners[0], t, runners[0].ClaimHead(main), "success")
	awaitVerification(w, main, "passed")
	bt.Eventually(t, "unpublished work after verification", func() bool { return gh.Creates() == 3 })
}
