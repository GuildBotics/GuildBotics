package branvil_test

import (
	"encoding/json"
	"net/http"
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
