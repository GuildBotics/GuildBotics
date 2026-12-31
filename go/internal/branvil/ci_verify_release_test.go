package branvil_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"guildbotics/go/internal/branvil"
	bt "guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/branvil/store"
)

func awaitVerification(w *bt.World, sha, state string) bt.J {
	w.T.Helper()
	var view bt.J
	bt.Eventually(w.T, "verification "+sha+" "+state, func() bool {
		view = w.OK(w.RepoPath()+"/verification", w.Rowan)
		return view.S("current", "sha") == sha && view.S("current", "state") == state
	})
	return view
}

func finishAs(r *bt.Runner, t *testing.T, attempt bt.J, conclusion string) {
	t.Helper()
	if status, view := r.Finish(attempt, conclusion); status != http.StatusOK {
		t.Fatalf("finish: %d %v", status, view)
	}
}

func TestOnlyTheOwnerReleasesAndReleaseTagsAreNeverPushed(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	main := w.Git("rev-parse", "main")
	feature := w.PushChange("feature", "a.txt", "a")
	path := w.RepoPath() + "/releases"
	view := w.OK(path, w.Rowan)
	if view.S("tag_prefix") != "release/" || len(view.Items("releases")) != 0 || !strings.HasPrefix(view.S("next_name"), "release/") {
		t.Fatalf("initial release view: %v", view)
	}
	w.Want(400, "GET", path+"?since=main", w.Owner, nil)
	w.Want(400, "POST", path, w.Owner, map[string]any{"sha": main, "name": "two words"})
	w.Want(403, "POST", path, w.Rowan, map[string]any{"sha": main})
	w.Want(400, "POST", path, w.Owner, map[string]any{"sha": "main"})
	awaitVerification(w, main, "passed")
	made := w.Want(200, "POST", path, w.Owner, map[string]any{"sha": main})
	releases := made.Items("releases")
	if len(releases) != 1 || releases[0].S("sha") != main || releases[0].S("name") != view.S("next_name") ||
		len(made.Items("points")) != 0 {
		t.Fatalf("release: %v", made)
	}
	remote := w.URL + "/git/" + bt.Repo + ".git"
	tags, err := bt.GitHTTP(t, w.Work, "rowan", w.Rowan, "ls-remote", remote, "refs/tags/*")
	if want := main + "\trefs/tags/" + releases[0].S("name"); err != nil || tags != want {
		t.Fatalf("tags: %q %v, want %q", tags, err, want)
	}
	for _, sha := range []string{main, feature} {
		got := w.Want(409, "POST", path, w.Owner, map[string]any{"sha": sha})
		if got.S("error", "code") != "release_not_newer" {
			t.Fatalf("release %s: %v", sha, got)
		}
	}
	owner := w.FixtureToken("alice", "push")
	for _, user := range [][2]string{{"alice", owner}, {"rowan", w.FixtureToken("rowan", "push")}} {
		for _, prefix := range []string{"release/", "stable/"} {
			out, err := bt.GitHTTP(t, w.Work, user[0], user[1], "push", "-q", remote, "HEAD:refs/tags/"+prefix+"by-hand")
			if err == nil || !strings.Contains(out, "is a release tag") {
				t.Fatalf("%s pushed a reserved tag: %s (%v)", user[0], out, err)
			}
		}
	}
	if out, err := bt.GitHTTP(t, w.Work, "rowan", w.FixtureToken("rowan", "push"), "push", "-q", remote, "HEAD:refs/tags/v1"); err != nil {
		t.Fatalf("ordinary tag: %s (%v)", out, err)
	}
}

func finishWithReleasePoint(t *testing.T, runner *bt.Runner, attempt bt.J) {
	t.Helper()
	status, out := runner.Post(attempt, "finish", map[string]any{"lease": attempt.S("lease"), "conclusion": "success",
		"image_digest": bt.RunnerDigest, "release_points": []string{"storage format 47 → 48"}})
	if status != 200 {
		t.Fatalf("finish: %d %v", status, out)
	}
}

func TestAReleasePointARunnerReportsHoldsBackNewerCommits(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	runner := bt.NewRunner(w, "points-runner")
	raised := w.Land("raise", []bt.File{{Path: ciPipelineFile, Content: bt.Pipeline("schema")}}, nil)
	attempt := runner.ClaimHead(raised)
	path := w.RepoPath() + "/releases"
	release := func(status int, code, sha string, name *string) bt.J {
		t.Helper()
		out := w.Want(status, "POST", path, w.Owner, map[string]any{"sha": sha, "name": name})
		if code != "" && out.S("error", "code") != code {
			t.Fatalf("release %s: %v, want %s", sha, out, code)
		}
		return out
	}
	release(409, "release_not_verified", raised, nil)
	finishWithReleasePoint(t, runner, attempt)
	awaitVerification(w, raised, "passed")
	points := w.OK(path, w.Owner).Items("points")
	if len(points) != 1 || points[0].S("sha") != raised {
		t.Fatalf("points: %v", points)
	}
	notes := points[0].Items("notes")
	if len(notes) != 1 || notes[0].S("job") != "schema" || notes[0].S("attempt_id") != attempt.S("attempt_id") ||
		notes[0].S("message") != "storage format 47 → 48" {
		t.Fatalf("notes: %v", notes)
	}
	newer := w.Land("later", []bt.File{{Path: "later.txt", Content: "later"}}, nil)
	finishAs(runner, t, runner.ClaimHead(newer), "success")
	awaitVerification(w, newer, "passed")
	name := "first"
	release(409, "release_point_first", newer, &name)
	made := release(200, "", raised, &name)
	if len(made.Items("points")) != 0 {
		t.Fatalf("released points remained: %v", made)
	}
	release(409, "release_tag_exists", newer, &name)
	broken := w.PushChange("broken-rule", ciPipelineFile, "[release]\ntag_prefix='invalid'\n")
	repo := w.OK(w.RepoPath(), w.Owner)
	w.Want(200, "PATCH", w.RepoPath(), w.Owner, map[string]any{"revision": repo.N("revision"), "default_branch": "broken-rule"})
	name = "next"
	release(409, "release_pipeline_invalid", broken, &name)
}

func TestVerificationBatchesMainKeepsFirstParentMarksAndPages(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	initial := w.Git("rev-parse", "main")
	awaitVerification(w, initial, "passed")
	runner := bt.NewRunner(w, "batch-runner")
	first := w.Land("first", []bt.File{{Path: ciPipelineFile, Content: bt.Pipeline("test")}}, nil)
	running := runner.ClaimHead(first)
	second := w.Land("second", []bt.File{{Path: "a.txt", Content: "second"}}, nil)
	third := w.Land("third", []bt.File{{Path: "a.txt", Content: "third"}}, nil)
	v := w.OK(w.RepoPath()+"/verification", w.Rowan)
	if v.S("state") != "verifying" || v.S("current", "sha") != first ||
		v.S("latest_verified", "sha") != initial || v.N("ahead") != 3 {
		t.Fatalf("running batch: %v", v)
	}
	finishAs(runner, t, running, "success")
	claim := runner.NextClaim()
	if claim.S("sha") != third {
		t.Fatalf("next batch: %v, want %s", claim, third)
	}
	finishAs(runner, t, claim, "success")
	v = awaitVerification(w, third, "passed")
	if v.S("state") != "verified" || v.N("ahead") != 0 || v.S("latest_verified", "sha") != third {
		t.Fatalf("verified batch: %v", v)
	}
	path := w.RepoPath() + "/verification/commits"
	for token, status := range map[string]int{"": 401, runner.Token: 403, w.Rowan: 200} {
		w.Want(status, "GET", path, token, nil)
	}
	page := w.OK(path+"?limit=1", w.Rowan)
	firstPage := page.Items("items")
	if len(firstPage) != 1 || firstPage[0].S("sha") != third || firstPage[0].S("mark") != "verified" {
		t.Fatalf("first page: %v", page)
	}
	page = w.OK(path+"?limit=2&cursor="+page.S("next_cursor"), w.Rowan)
	items := page.Items("items")
	if len(items) != 2 || items[0].S("sha") != second || items[0].S("covered_by", "sha") != third ||
		items[1].S("sha") != first || items[1].S("mark") != "verified" {
		t.Fatalf("second page: %v", page)
	}
	checks := w.OK(w.RepoPath()+"/commits/"+second+"/checks", w.Rowan)
	if checks.S("verification", "covered_by", "sha") != third {
		t.Fatalf("coverage: %v", checks)
	}
	feature := w.PushChange("unmerged", "f.txt", "new")
	if check := w.OK(w.RepoPath()+"/commits/"+feature+"/checks", w.Rowan); check.At("verification").V != nil {
		t.Fatalf("feature got a verification mark: %v", check)
	}
}

func TestAHeadCheckNotifiesVerificationSubscribersWithoutAMainChange(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	runner := bt.NewRunner(w, "verification-events")
	main := w.Land("setup", []bt.File{{Path: ciPipelineFile, Content: bt.Pipeline("test")}}, nil)
	finishAs(runner, t, runner.ClaimHead(main), "success")
	awaitVerification(w, main, "passed")
	head := w.PushChange("feature", "feature.txt", "feature")
	w.OpenPull("feature", []any{})
	attempt := runner.ClaimHead(head)
	events := w.Events(w.Rowan)
	defer events.Close()
	finishAs(runner, t, attempt, "success")
	events.Expect(map[string]any{"kind": "check", "path": bt.Repo, "id": head},
		map[string]any{"kind": "verification", "path": bt.Repo})
	if got := w.OK(w.RepoPath()+"/verification", w.Rowan).S("latest_verified", "sha"); got != main {
		t.Fatalf("verified commit after feature check = %s, want %s", got, main)
	}
}

func TestMainFailureCreatesOneRepairAndManualRetryClosesIt(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	runners := []*bt.Runner{bt.NewRunner(w, "repair-runner"), bt.NewRunner(w, "spare-runner")}
	head := w.Land("broken", []bt.File{{Path: ciPipelineFile, Content: bt.Pipeline("test") + "paths=['src/**']\n"}}, nil)
	var attempts []bt.J
	for i := range 4 {
		runner := runners[i%2]
		c := runner.NextClaim()
		if c.S("sha") != head {
			t.Fatalf("unexpected attempt: %v", c)
		}
		if status, _ := runner.Raw("POST", c, "log", []byte("@mira\n```\ntext")); status != 200 {
			t.Fatalf("log upload: %d", status)
		}
		attempts = append(attempts, c)
		finishAs(runner, t, c, "failure")
	}
	v := awaitVerification(w, head, "failed")
	if v.S("failing_since") != head || v.N("current", "retry", "number") != 3 {
		t.Fatalf("failed main: %v", v)
	}
	path := w.RepoPath() + "/verification"
	bt.Eventually(t, "repair assigned", func() bool {
		v = w.OK(path, w.Owner)
		return v.N("repair", "number") != 0
	})
	number := int(v.N("repair", "number"))
	ticket := fmt.Sprintf("%s/tickets/%d", w.RepoPath(), number)
	got := w.OK(ticket, w.Owner)
	if got.S("lane") != "ready" || got.S("assignee", "name") != "mira" ||
		!strings.Contains(got.S("body"), "## Failed jobs") {
		t.Fatalf("repair ticket: %v", got)
	}
	if !strings.Contains(got.S("body"), "\n````\n&#64;mira\n```\ntext\n````\n") {
		t.Fatalf("unsafe failure log: %s", got.S("body"))
	}

	// Neither head changes src. The second also has a successful paths source.
	for _, content := range []string{"one", "two"} {
		sha := w.PushChange("fix", "docs.md", content)
		if content == "one" {
			w.OpenPull("fix", []any{map[string]any{"url": got.S("url"), "closes": false}})
		}
		job := runners[0].ClaimHead(sha)
		if job.At("reuse").V != nil || job.B("reuse_only") {
			t.Fatalf("repair reused a paths result: %v", job)
		}
		finishAs(runners[0], t, job, "success")
	}
	id := attempts[len(attempts)-1].S("attempt_id")
	w.Want(200, "POST", w.RepoPath()+"/jobs/"+id+"/retry", w.Owner, map[string]any{})
	runner := runners[0]
	c := runner.NextClaim()
	if c.S("sha") != head || c.At("reuse").V != nil {
		t.Fatalf("manual retry: %v", c)
	}
	finishAs(runner, t, c, "failure")
	for _, worker := range []*bt.Runner{runners[1], runners[0], runners[1]} {
		c = worker.ClaimHead(head)
		finishAs(worker, t, c, "failure")
	}
	wantRepairFailureComment(w, ticket, "main", head, "Still failing after its failed jobs were retried", c)
	w.Want(200, "POST", w.RepoPath()+"/jobs/"+c.S("attempt_id")+"/retry", w.Owner, map[string]any{})
	finishAs(runner, t, runner.ClaimHead(head), "success")
	awaitVerification(w, head, "passed")
	if got := w.OK(ticket, w.Owner); got.S("state") != "closed" {
		t.Fatalf("verification left repair open: %v", got)
	}
}

func wantRepairFailureComment(w *bt.World, ticket, branch, sha, reason string, attempt bt.J) {
	w.T.Helper()
	want := fmt.Sprintf("Verification of %s failed again at %.7s.\n\n- %s: test — %s/workspaces/%s/jobs/%s\n\n### test\n",
		branch, sha, reason, w.URL, strings.Replace(bt.Repo, "/", "/repos/", 1), attempt.S("attempt_id"))
	bt.Eventually(w.T, "repair failure comment", func() bool {
		for _, comment := range w.OK(ticket+"/comments", w.Owner).Items("items") {
			if text := comment.S("body"); strings.HasPrefix(text, "Verification of ") {
				if !strings.HasPrefix(text, want) {
					w.T.Fatalf("repair comment: %q, want prefix %q", text, want)
				}
				return true
			}
		}
		return false
	})
}

func TestAHeadReusesMatchingPathsUntilMainVerification(t *testing.T) {
	t.Parallel()
	t.Run("fast-forward", func(t *testing.T) { testPathsReuseOnMain(t, false) })
	t.Run("merge commit", func(t *testing.T) { testPathsReuseOnMain(t, true) })
}

func testPathsReuseOnMain(t *testing.T, diverge bool) {
	t.Helper()
	w := bt.NewWorld(t, nil)
	runner := bt.NewRunner(w, "reuse-runner")
	pipeline := ciMark(bt.Pipeline("lint"), "required", "lint") + "paths=['src/**']\n"
	base := w.Land("setup", []bt.File{{Path: ciPipelineFile, Content: pipeline}}, nil)
	finishAs(runner, t, runner.ClaimHead(base), "success")
	awaitVerification(w, base, "passed")
	source := w.PushChange("feature", "src/a.txt", "changed")
	pull := w.OpenPull("feature", []any{})
	n := numberOf(pull)
	original := runner.ClaimHead(source)
	finishAs(runner, t, original, "success")

	head := w.PushChange("feature", "docs.md", "only docs")
	reused := runner.ClaimHead(head)
	if reused.S("reuse", "attempt_id") != original.S("attempt_id") || reused.S("reuse", "basis") != "paths" || !reused.B("reuse_only") {
		t.Fatalf("no usable paths source: %v", reused)
	}
	status, out := runner.Post(reused, "finish", map[string]any{"lease": reused.S("lease"), "conclusion": "success",
		"reused_from": original.S("attempt_id"), "image_digest": bt.RunnerDigest})
	if status != 200 {
		t.Fatalf("reuse: %d %v", status, out)
	}
	check := bt.Check(t, w.Checks(n), "lint")
	if check.S("conclusion") != "success" || check.S("reused_from", "sha") != source ||
		check.S("reused_from", "basis") != "paths" {
		t.Fatalf("reused check: %v", check)
	}
	if diverge {
		base = w.Land("advance-main", []bt.File{{Path: "src/base.txt", Content: "main advanced"}}, runner)
		awaitVerification(w, base, "passed")
	}
	w.Want(200, "POST", w.PullPath(n)+"/merge", w.Owner,
		map[string]any{"expected_head": head, "expected_base": base})
	w.SyncMain()
	main := w.Git("rev-parse", "main")
	if (main != head) != diverge {
		t.Fatalf("unexpected main commit %s for head %s", main, head)
	}
	real := runner.ClaimHead(main)
	if real.S("attempt_id") == reused.S("attempt_id") || real.At("reuse").V != nil {
		t.Fatalf("main accepted a paths reuse: %v", real)
	}
	if !diverge {
		finishAs(runner, t, real, "success")
		awaitVerification(w, main, "passed")
		return
	}
	spare := bt.NewRunner(w, "reuse-spare")
	finishAs(runner, t, real, "failure")
	for _, worker := range []*bt.Runner{spare, runner, spare} {
		real = worker.ClaimHead(main)
		finishAs(worker, t, real, "failure")
	}
	var repair bt.J
	var repairPath string
	bt.Eventually(t, "repair for the paths reuse", func() bool {
		verification := w.OK(w.RepoPath()+"/verification", w.Owner)
		if n := int(verification.N("repair", "number")); n != 0 {
			repairPath = fmt.Sprintf("%s/tickets/%d", w.RepoPath(), n)
			repair = w.OK(repairPath, w.Owner)
			return true
		}
		return false
	})
	body := repair.S("body")
	if !strings.Contains(body, fmt.Sprintf("| reused %.7s (same contents of paths) |", source)) ||
		!strings.Contains(body, "No pull request's head in the range ran lint:") {
		t.Fatalf("repair range: %s", body)
	}
	w.Want(200, "POST", w.RepoPath()+"/jobs/"+real.S("attempt_id")+"/retry", w.Owner, map[string]any{})
	finishAs(runner, t, runner.ClaimHead(main), "success")
	awaitVerification(w, main, "passed")
	if repair = w.OK(repairPath, w.Owner); repair.S("state") != "closed" {
		t.Fatalf("passing main left repair open: %v", repair)
	}
	w.Stop()
	narrowings := bt.Records(t, branvil.Layout(w.Data).DB(), store.CINarrowings)
	if len(narrowings) != 1 || (bt.J{V: narrowings[0]}).S("conclusion") != "abandoned" {
		t.Fatalf("passing main left diagnostic narrowing active: %v", narrowings)
	}
}

func TestNarrowingFindsTheFirstFailureAndKeepsVerifiedChecks(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	runners := []*bt.Runner{bt.NewRunner(w, "narrow-first"), bt.NewRunner(w, "narrow-second")}
	base := w.Land("setup", []bt.File{{Path: ciPipelineFile, Content: bt.Pipeline("test")}}, nil)
	old := runners[0].ClaimHead(base)
	finishAs(runners[0], t, old, "success")
	awaitVerification(w, base, "passed")
	branch := "bad"
	w.Git("checkout", "-qb", branch)
	commits := []string{base}
	for i := 1; i <= 3; i++ {
		w.Git("commit", "--allow-empty", "-qm", fmt.Sprintf("intermediate %d", i))
		commits = append(commits, w.Git("rev-parse", "HEAD"))
	}
	bad := w.PushChange(branch, "bad.txt", "bad")
	pull := w.OpenPull(branch, []any{})
	w.Want(200, "POST", w.PullPath(numberOf(pull))+"/merge", w.Owner,
		map[string]any{"expected_head": bad, "expected_base": base})
	for i := range 4 {
		runner := runners[i%2]
		attempt := runner.NextClaim()
		if attempt.S("sha") != bad {
			t.Fatalf("protected retry of %s: %v", bad, attempt)
		}
		finishAs(runner, t, attempt, "failure")
	}
	awaitVerification(w, bad, "failed")
	runner := runners[0]
	for i, position := range []int{0, 2, 3, 2, 3} {
		probe := runner.NextClaim()
		if probe.S("sha") != commits[position] || probe.S("attempt_id") == old.S("attempt_id") || probe.At("reuse").V != nil {
			t.Fatalf("probe of position %d (%s): %v", position, commits[position], probe)
		}
		conclusion := "success"
		if position == 3 {
			conclusion = "failure"
		}
		finishAs(runner, t, probe, conclusion)
		if i == 0 {
			w.Restart()
			runner = bt.RunnerAt(t, w.URL, runner.Token)
		}
	}
	bt.Eventually(t, "narrowing hint on repair ticket", func() bool {
		v := w.OK(w.RepoPath()+"/verification", w.Owner)
		if number := int(v.N("repair", "number")); number != 0 {
			comments := w.OK(fmt.Sprintf("%s/tickets/%d/comments", w.RepoPath(), number), w.Owner)
			for _, comment := range comments.Items("items") {
				if text := comment.S("body"); strings.Contains(text, fmt.Sprintf("Hint: test passes at %.7s and fails at %.7s", commits[2], commits[3])) {
					return true
				}
			}
		}
		return false
	})
	check := bt.Check(t, w.CommitChecks(base), "test")
	if check.S("attempt_id") != old.S("attempt_id") || check.S("conclusion") != "success" {
		t.Fatalf("probe changed verified checks: %v", check)
	}
}

func TestCollectingBranchFailureBlocksChildUntilItsRepairPasses(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	runner := bt.NewRunner(w, "collection-runner")
	base := w.Land("setup", []bt.File{{Path: ciPipelineFile, Content: ciMark(bt.Pipeline("test"), "required", "test")}}, nil)
	finishAs(runner, t, runner.ClaimHead(base), "success")
	awaitVerification(w, base, "passed")
	repo := w.OK(w.RepoPath(), w.Owner)
	w.Want(200, "PATCH", w.RepoPath(), w.Owner, map[string]any{"revision": repo.N("revision"), "hold_while_failing": true})
	parent := w.Ticket("Parent")
	w.Want(201, "POST", w.RepoPath()+"/tickets", w.Mira, map[string]any{"title": "Child", "parent": parent.S("url")})
	zeroBranch := "ticket/0" + parent.S("key")
	zeroHead := w.PushChange(zeroBranch, "zero.txt", "zero")
	w.Want(201, "POST", w.RepoPath()+"/pulls", w.Mira, map[string]any{
		"head": zeroBranch, "base": "main", "draft": true, "title": "Ordinary draft",
	})
	finishAs(runner, t, runner.ClaimHead(zeroHead), "failure")
	w.Git("checkout", "-q", "main")
	zeroChild := w.PushChange("zero-child", "zero-child.txt", "child")
	zeroPull := w.Want(201, "POST", w.RepoPath()+"/pulls", w.Mira, map[string]any{
		"head": "zero-child", "base": zeroBranch, "title": "Child of ordinary draft",
	}).At("pull")
	finishAs(runner, t, runner.ClaimHead(zeroChild), "success")
	if checks := w.Checks(numberOf(zeroPull)); !checks.Null("base_failure") {
		t.Fatalf("ordinary draft reported a collection failure: %v", checks)
	}
	w.Git("checkout", "-q", "main")
	branch := "ticket/" + parent.S("key")
	head := w.PushChange(branch, "parent.txt", "parent")
	w.Want(201, "POST", w.RepoPath()+"/pulls", w.Mira, map[string]any{
		"head": branch, "base": "main", "draft": true, "title": "Collecting",
	})
	collect := runner.ClaimHead(head)
	finishAs(runner, t, collect, "failure")

	child := w.PushChange("child", "child.txt", "child")
	pull := w.Want(201, "POST", w.RepoPath()+"/pulls", w.Mira, map[string]any{
		"head": "child", "base": branch, "title": "Child",
	}).At("pull")
	n := uint64(pull.N("number"))
	finishAs(runner, t, runner.ClaimHead(child), "success")
	var repair uint64
	bt.Eventually(t, "collection repair", func() bool {
		checks := w.Checks(n)
		repair = uint64(checks.N("base_failure", "repair", "number"))
		return checks.S("base_failure", "sha") == head && repair != 0
	})
	w.Want(409, "POST", w.PullPath(n)+"/merge", w.Owner, map[string]any{"expected_head": child, "expected_base": head})
	w.Want(200, "POST", w.RepoPath()+"/jobs/"+collect.S("attempt_id")+"/retry", w.Owner, map[string]any{})
	retried := runner.ClaimHead(head)
	finishAs(runner, t, retried, "failure")
	path := fmt.Sprintf("%s/tickets/%d", w.RepoPath(), repair)
	if body := w.OK(path, w.Owner).S("body"); !strings.Contains(body, branch+" has not passed verification yet.") ||
		!strings.Contains(body, "No default responder is chosen for this repository; mira authored its most recently merged pull request by a member.") {
		t.Fatalf("collection repair body: %s", body)
	}
	wantRepairFailureComment(w, path, branch, head, "Still failing at this commit", retried)
	w.Want(200, "POST", w.RepoPath()+"/jobs/"+retried.S("attempt_id")+"/retry", w.Owner, map[string]any{})
	finishAs(runner, t, runner.ClaimHead(head), "success")
	bt.Eventually(t, "collection repair to close", func() bool { return w.OK(path, w.Owner).S("state") == "closed" })
	w.Want(200, "POST", w.PullPath(n)+"/merge", w.Owner, map[string]any{"expected_head": child, "expected_base": head})
}

func TestMainHoldBlocksLocalMergeUntilVerificationRecovers(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	repo := w.OK(w.RepoPath(), w.Owner)
	w.Want(200, "PATCH", w.RepoPath(), w.Owner, map[string]any{"revision": repo.N("revision"), "hold_while_failing": true})
	runners := []*bt.Runner{bt.NewRunner(w, "hold-first"), bt.NewRunner(w, "hold-second")}
	bad := w.Land("broken", []bt.File{{Path: ciPipelineFile, Content: bt.Pipeline("test")}}, nil)
	var failed bt.J
	for i := range 4 {
		runner := runners[i%2]
		failed = runner.NextClaim()
		if failed.S("sha") != bad {
			t.Fatalf("main attempt: %v", failed)
		}
		finishAs(runner, t, failed, "failure")
	}
	awaitVerification(w, bad, "failed")
	head := w.PushChange("feature", "ok.txt", "good")
	pull := w.OpenPull("feature", []any{})
	path := w.PullPath(numberOf(pull))
	finishAs(runners[0], t, runners[0].ClaimHead(head), "success")
	bt.Eventually(t, "landing to show repair hold", func() bool {
		for _, b := range w.OK(path, w.Owner).Items("landing", "blockers") {
			if b.S("code") == "held" && b.N("held", "number") != 0 {
				return true
			}
		}
		return false
	})
	input := map[string]any{"expected_head": head, "expected_base": bad}
	w.Want(409, "POST", path+"/merge", w.Owner, input)
	w.Want(200, "POST", w.RepoPath()+"/jobs/"+failed.S("attempt_id")+"/retry", w.Owner, map[string]any{})
	finishAs(runners[0], t, runners[0].ClaimHead(bad), "success")
	awaitVerification(w, bad, "passed")
	w.Want(200, "POST", path+"/merge", w.Owner, input)
}

func TestVerificationCompletesWithoutAJobOrWithAnInvalidPipeline(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	initial := w.Git("rev-parse", "main")
	if v := awaitVerification(w, initial, "passed"); v.S("latest_verified", "sha") != initial || len(v.Items("current", "failed_jobs")) != 0 {
		t.Fatalf("empty pipeline: %v", v)
	}
	// The owner can set a branch as the repository's main, including one
	// that would be refused by landing for its invalid pipeline.
	broken := w.PushChange("broken", ciPipelineFile, "[[jobs]]\nname=42\n")
	repo := w.OK(w.RepoPath(), w.Owner)
	w.Want(200, "PATCH", w.RepoPath(), w.Owner, map[string]any{"revision": repo.N("revision"), "default_branch": "broken"})
	if _, err := w.Service.ReconcileCI(t.Context()); err != nil {
		t.Fatal(err)
	}
	v := awaitVerification(w, broken, "failed")
	jobs := v.Items("current", "failed_jobs")
	if len(jobs) != 1 || jobs[0].S("name") != "pipeline" || !jobs[0].Null("attempt_id") ||
		v.S("latest_verified", "sha") != initial || v.S("failing_since") != broken {
		t.Fatalf("invalid pipeline: %v", v)
	}
}

func TestRetentionKeepsTheNewestVerifiedCommitAndThenTheReleaseRange(t *testing.T) {
	t.Parallel()
	for _, withRelease := range []bool{false, true} {
		t.Run(fmt.Sprint(withRelease), func(t *testing.T) {
			w := bt.NewWorld(t, nil)
			runner := bt.NewRunner(w, "retention-runner")
			pipeline := bt.ArtifactPipeline("test")
			type completed struct{ sha, id string }
			var tips []completed
			branches := []bt.File{{Path: ciPipelineFile, Content: pipeline}, {Path: "newest.txt", Content: "newest"}}
			if withRelease {
				branches = []bt.File{{Path: ciPipelineFile, Content: pipeline}, {Path: "week.txt", Content: "week"},
					{Path: "released.txt", Content: "released"}, {Path: "pending.txt", Content: "pending"}}
			}
			for i, file := range branches {
				sha := w.Land(fmt.Sprintf("part%d", i), []bt.File{file}, nil)
				attempt := runner.ClaimHead(sha)
				if status, body := runner.Raw("POST", attempt, "log", []byte("retained log\n")); status != 200 {
					t.Fatalf("log: %d %s", status, body)
				}
				if status, body := runner.Raw("PUT", attempt, "artifacts/report", ciZip()); status != 200 {
					t.Fatalf("artifact: %d %s", status, body)
				}
				finishAs(runner, t, attempt, "success")
				awaitVerification(w, sha, "passed")
				tips = append(tips, completed{sha, attempt.S("attempt_id")})
				if withRelease && i == 2 {
					w.Want(200, "POST", w.RepoPath()+"/releases", w.Owner, map[string]any{"sha": sha})
				}
			}
			w.Stop()
			bt.EditRecords(t, branvil.Layout(w.Data).DB(), store.CIAttempts, func(a map[string]any) {
				if a["finished_at"] != nil {
					days := 31
					if withRelease && a["id"] == tips[1].id {
						days = 8
					}
					a["finished_at"] = time.Now().UTC().AddDate(0, 0, -days).Format("2006-01-02T15:04:05.000Z")
				}
			})
			w.Restart()
			log := func(attempt string) bt.J {
				return w.OK(w.RepoPath()+"/jobs/"+attempt+"/log", w.Mira)
			}
			bt.Eventually(t, "retention to prune the oldest log and artifact", func() bool {
				status, _ := w.Artifact(tips[0].sha, "report", w.Mira)
				if !log(tips[0].id).B("pruned") || status != 404 {
					return false
				}
				if withRelease {
					status, _ = w.Artifact(tips[1].sha, "report", w.Mira)
				}
				return status == 404
			})
			start := 1
			if withRelease {
				status, _ := w.Artifact(tips[1].sha, "report", w.Mira)
				if j := log(tips[1].id); j.B("pruned") || j.S("log") != "retained log\n" || status != 404 {
					t.Fatalf("week-old job: artifact status %d, log %v", status, j)
				}
				start = 2
			} else {
				w.Want(200, "POST", w.RepoPath()+"/releases", w.Owner, map[string]any{"sha": tips[1].sha})
			}
			for _, kept := range tips[start:] {
				status, body := w.Artifact(kept.sha, "report", w.Mira)
				if j := log(kept.id); j.B("pruned") || j.S("log") != "retained log\n" || status != 200 || !bytes.Equal(body, ciZip()) {
					t.Fatalf("retained job: artifact status %d, log %v", status, j)
				}
			}
		})
	}
}

func TestRepairCreationNotifiesOnceAndRecoverySendsNothing(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	notices := make(chan string, 4)
	var calls atomic.Int32
	hook := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		calls.Add(1)
		var notice struct {
			Text string `json:"text"`
		}
		if err := json.NewDecoder(request.Body).Decode(&notice); err != nil {
			response.WriteHeader(400)
			return
		}
		select {
		case notices <- notice.Text:
		default:
		}
		response.WriteHeader(200)
	}))
	defer hook.Close()
	setGitHubWebhook(w, hook)
	runners := []*bt.Runner{bt.NewRunner(w, "notice-first"), bt.NewRunner(w, "notice-second")}
	sha := w.Land("broken", []bt.File{{Path: ciPipelineFile, Content: bt.Pipeline("test")}}, nil)
	var failed bt.J
	for i := range 4 {
		runner := runners[i%2]
		failed = runner.NextClaim()
		finishAs(runner, t, failed, "failure")
	}
	bt.Eventually(t, "repair notice", func() bool { return len(notices) > 0 })
	if note := <-notices; !strings.Contains(note, "Main verification failed") || !strings.Contains(note, "Repair ticket:") {
		t.Fatalf("repair notice: %q", note)
	}
	w.Want(200, "POST", w.RepoPath()+"/jobs/"+failed.S("attempt_id")+"/retry", w.Owner, map[string]any{})
	finishAs(runners[0], t, runners[0].ClaimHead(sha), "success")
	awaitVerification(w, sha, "passed")
	w.Stop()
	if calls.Load() != 1 {
		t.Fatalf("webhook requests: %d", calls.Load())
	}
	for _, record := range bt.Records(t, branvil.Layout(w.Data).DB(), store.Tickets) {
		ticket := bt.J{V: record}
		if ticket.At("repair").V != nil && (!ticket.Null("repair", "notice") || ticket.S("state") != "closed") {
			t.Fatalf("repair notice state: %v", ticket)
		}
	}
}

func releasePlanInput(slot, zone string) map[string]any {
	return map[string]any{"schedule": []string{slot}, "time_zone": zone}
}

func TestOwnerControlsAutomaticReleasesWithTheSchedule(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	path := w.RepoPath() + "/releases"
	rev := w.OK(w.RepoPath(), w.Owner).N("revision")
	patch := map[string]any{"revision": rev, "release_plan": releasePlanInput("12:00", "Asia/Tokyo")}
	w.Want(403, "PATCH", w.RepoPath(), w.Rowan, patch)
	w.Want(200, "PATCH", w.RepoPath(), w.Owner, patch)
	patch["release_plan"] = releasePlanInput("*:45", "UTC")
	w.Want(409, "PATCH", w.RepoPath(), w.Owner, patch)
	patch["revision"] = rev + 1
	for _, plan := range []any{releasePlanInput("24:00", "UTC"), releasePlanInput("*:00", "Mars/Base")} {
		patch["release_plan"] = plan
		w.Want(400, "PATCH", w.RepoPath(), w.Owner, patch)
	}
	if v := w.OK(path, w.Owner); v.S("time_zone") != "Asia/Tokyo" || v.S("next_at") == "" {
		t.Fatal(v)
	}
	runner := bt.NewRunner(w, "schedule-runner")
	pipeline := "[release]\nschedule=['12:00']\ntime_zone='Asia/Tokyo'\n" + bt.Pipeline("test")
	head := w.Land("schedule", []bt.File{{Path: ciPipelineFile, Content: pipeline}}, nil)
	finishAs(runner, t, runner.ClaimHead(head), "success")
	awaitVerification(w, head, "passed")
	w.Want(400, "POST", path, w.Owner, map[string]any{"paused": true})
	w.Want(400, "POST", path, w.Owner, map[string]any{"paused": true, "sha": head})
	patch["release_plan"] = map[string]any{"schedule": []string{}, "time_zone": "UTC"}
	w.Want(200, "PATCH", w.RepoPath(), w.Owner, patch)
	got := w.OK(path, w.Rowan)
	if _, exists := got.V.(map[string]any)["paused"]; exists || !got.Null("next_at") || len(got.Items("schedule")) != 0 {
		t.Fatal(got)
	}
	if got := w.Want(200, "POST", path, w.Owner, map[string]any{"sha": head}); len(got.Items("releases")) != 1 {
		t.Fatalf("manual: %v", got)
	}
}

func TestAReservedReleaseTagsItsCommitOnceItPasses(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	runners := []*bt.Runner{bt.NewRunner(w, "reserve-first"), bt.NewRunner(w, "reserve-second")}
	path := w.RepoPath() + "/releases"
	initial := w.Git("rev-parse", "main")
	awaitVerification(w, initial, "passed")
	reserve := func(status int, token, sha string, on bool) bt.J {
		t.Helper()
		return w.Want(status, "POST", path, token, map[string]any{"sha": sha, "reserve": on})
	}
	wantReserved := func(view bt.J, sha, mark string) {
		t.Helper()
		got := view.Items("reserved")
		if len(got) != 1 || got[0].S("sha") != sha || got[0].S("mark") != mark || len(view.Items("releases")) != 0 {
			t.Fatalf("reserved %v, releases %v, want %s %s and no release", got, view.Items("releases"), sha, mark)
		}
	}

	withdrawn := w.Land("withdrawn", []bt.File{{Path: ciPipelineFile, Content: bt.Pipeline("test")}}, nil)
	claim := runners[0].ClaimHead(withdrawn)
	reserve(403, w.Rowan, withdrawn, true)
	w.Want(400, "POST", path, w.Owner, map[string]any{"sha": withdrawn, "reserve": true, "name": "chosen"})
	wantReserved(reserve(200, w.Owner, withdrawn, true), withdrawn, "verifying")
	if view := reserve(200, w.Owner, withdrawn, false); len(view.Items("reserved")) != 0 {
		t.Fatalf("withdrawn reservation: %v", view)
	}
	reserved := w.Land("reserved", []bt.File{{Path: "a.txt", Content: "reserved"}}, nil)
	if got := reserve(409, w.Owner, reserved, true); got.S("error", "code") != "release_not_verified" {
		t.Fatalf("reserved a commit no verification covers yet: %v", got)
	}
	finishAs(runners[0], t, claim, "success")

	attempt := runners[0].ClaimHead(reserved)
	reserve(200, w.Owner, reserved, true)
	for i := range 4 {
		if i > 0 {
			attempt = runners[i%2].ClaimHead(reserved)
		}
		finishAs(runners[i%2], t, attempt, "failure")
	}
	awaitVerification(w, reserved, "failed")
	w.Restart()
	for i, runner := range runners {
		runners[i] = bt.RunnerAt(t, w.URL, runner.Token)
	}
	wantReserved(w.OK(path, w.Rowan), reserved, "failed")

	w.Want(200, "POST", w.RepoPath()+"/jobs/"+attempt.S("attempt_id")+"/retry", w.Owner, map[string]any{})
	attempt = runners[0].ClaimHead(reserved)
	wantReserved(w.OK(path, w.Rowan), reserved, "verifying")
	later := w.Land("later", []bt.File{{Path: "a.txt", Content: "later"}}, nil)
	finishAs(runners[0], t, attempt, "success")
	wantReleased := func() {
		t.Helper()
		var view bt.J
		bt.Eventually(t, "the reserved release", func() bool {
			view = w.OK(path, w.Rowan)
			return len(view.Items("releases")) != 0
		})
		releases := view.Items("releases")
		if len(releases) != 1 || releases[0].S("sha") != reserved || len(view.Items("reserved")) != 0 {
			t.Fatalf("released view: %v", view)
		}
		tags, err := bt.GitHTTP(t, w.Work, "rowan", w.Rowan, "ls-remote", w.URL+"/git/"+bt.Repo+".git", "refs/tags/*")
		if want := reserved + "\trefs/tags/" + releases[0].S("name"); err != nil || tags != want {
			t.Fatalf("tags: %q %v, want %q", tags, err, want)
		}
	}
	wantReleased()
	for _, body := range []map[string]any{{"sha": reserved}, {"sha": reserved, "reserve": true}} {
		if got := w.Want(409, "POST", path, w.Owner, body); got.S("error", "code") != "release_not_newer" {
			t.Fatalf("released twice: %v", got)
		}
	}
	finishAs(runners[0], t, runners[0].ClaimHead(later), "success")
	awaitVerification(w, later, "passed")
	wantReleased()
}

func TestWaitingReservationReleasesFirstPassingBatch(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"alone", "together", "after failure", "retry", "schedule", "manual"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			w := bt.NewWorld(t, nil)
			path := w.RepoPath() + "/releases"
			runner := bt.NewRunner(w, "batch")
			first := w.Land("first", []bt.File{{Path: ciPipelineFile, Content: bt.Pipeline("test")}}, nil)
			claim := runner.ClaimHead(first)
			land := func(name string) string {
				return w.Land(name, []bt.File{{Path: "file", Content: name}}, nil)
			}
			sha := land("waiting")
			reserve := map[string]any{"sha": sha, "reserve": true, "include_later": true}
			w.Want(403, "POST", path, w.Rowan, reserve)
			w.Want(400, "POST", path, w.Owner, map[string]any{"sha": sha, "include_later": true})
			w.Want(200, "POST", path, w.Owner, reserve)
			withdraw := map[string]any{"sha": sha, "reserve": false}
			w.Want(403, "POST", path, w.Rowan, withdraw)
			if got := w.Want(200, "POST", path, w.Owner, withdraw); len(got.Items("reserved")) != 0 {
				t.Fatal(got)
			}
			w.Want(200, "POST", path, w.Owner, reserve)
			check := func(mark, target string) {
				t.Helper()
				v := w.OK(path, w.Rowan)
				row := v.At("reserved", 0)
				if len(v.Items("reserved")) != 1 || row.S("sha") != sha || !row.B("include_later") ||
					row.S("mark") != mark || row.S("target_sha") != target || len(v.Items("releases")) != 0 {
					t.Fatalf("want %s %s for %s, got %v", mark, target, sha, v)
				}
			}
			check("waiting", "")
			target := sha
			if scenario != "alone" {
				target = land("batch")
			}
			held := scenario == "manual" || scenario == "schedule"
			if held {
				finishWithReleasePoint(t, runner, claim)
			} else {
				finishAs(runner, t, claim, "success")
			}
			claim = runner.ClaimHead(target)
			check("verifying", target)
			if v := w.Want(409, "POST", path, w.Owner, reserve); v.S("error", "code") != "release_verification_changed" {
				t.Fatal(v)
			}
			if scenario == "after failure" || scenario == "retry" {
				second := bt.NewRunner(w, "batch-second")
				for i := range 4 {
					r := []*bt.Runner{runner, second}[i%2]
					if i > 0 {
						claim = r.ClaimHead(target)
					}
					finishAs(r, t, claim, "failure")
				}
				awaitVerification(w, target, "failed")
				w.Restart()
				check("failed", target)
				runner = bt.RunnerAt(t, w.URL, runner.Token)
				if scenario == "retry" {
					w.Want(200, "POST", w.RepoPath()+"/jobs/"+claim.S("attempt_id")+"/retry", w.Owner, map[string]any{})
				} else {
					target = land("fix")
				}
				claim = runner.ClaimHead(target)
				check("verifying", target)
			}
			if held {
				finishAs(runner, t, claim, "success")
				awaitVerification(w, target, "passed")
				check("verified", target)
				if scenario == "manual" {
					w.Want(200, "POST", path, w.Owner, map[string]any{"sha": first})
				} else {
					// Resume at a missed slot with both releases ready.
					w.Want(200, "PATCH", w.RepoPath(), w.Owner, map[string]any{
						"revision":     w.OK(w.RepoPath(), w.Owner).N("revision"),
						"release_plan": releasePlanInput("12:00", "UTC"),
					})
					w.Stop()
					bt.EditRecords(t, branvil.Layout(w.Data).DB(), store.CIReleases, func(v map[string]any) {
						v["last_slot"] = "2000-01-01T12:00:00Z"
					})
					w.Restart()
				}
				bt.Eventually(t, "point then reserved batch", func() bool {
					v := w.OK(path, w.Owner)
					return len(v.Items("reserved")) == 0 && len(v.Items("releases")) == 2 &&
						v.S("releases", 0, "sha") == target && v.S("releases", 1, "sha") == first
				})
				return
			}
			later := land("later")
			finishAs(runner, t, claim, "success")
			finishAs(runner, t, runner.ClaimHead(later), "success")
			awaitVerification(w, later, "passed")
			bt.Eventually(t, "first passing batch released", func() bool {
				return len(w.OK(path, w.Owner).Items("releases")) > 0
			})
			w.Want(409, "POST", path, w.Owner, map[string]any{"sha": target})
			v := w.OK(path, w.Owner)
			if len(v.Items("reserved")) != 0 || len(v.Items("releases")) != 1 || v.S("releases", 0, "sha") != target {
				t.Fatalf("want only %s, got %v", target, v)
			}
		})
	}
}

func TestReleaseViewKeepsOlderPrefixesAndFiltersTheFirstParentHistory(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	path := w.RepoPath() + "/releases"
	rev := w.OK(w.RepoPath(), w.Owner).N("revision")
	patch := map[string]any{"revision": rev, "release_plan": releasePlanInput("12:00", "Asia/Tokyo")}
	w.Want(200, "PATCH", w.RepoPath(), w.Owner, patch)
	base := w.Git("rev-parse", "main")
	awaitVerification(w, base, "passed")
	w.Want(200, "POST", path, w.Owner, map[string]any{"sha": base, "name": "first"})
	runner := bt.NewRunner(w, "prefix-runner")
	pipeline := "[release]\ntag_prefix='v-'\nschedule=['12:00']\ntime_zone='Asia/Tokyo'\n" + bt.Pipeline("test")
	head := w.Land("prefix", []bt.File{{Path: ciPipelineFile, Content: pipeline}}, nil)
	finishAs(runner, t, runner.ClaimHead(head), "success")
	awaitVerification(w, head, "passed")
	result := w.Want(200, "POST", path, w.Owner, map[string]any{"sha": head, "name": "second"})
	releases := result.Items("releases")
	if len(releases) != 2 || releases[0].B("has_other_commits") || releases[0].S("name") != "v-second" || releases[1].S("name") != "release/first" ||
		result.S("time_zone") != "Asia/Tokyo" || result.S("next_at") == "" {
		t.Fatalf("releases under changed prefix: %v", result)
	}
	result = w.OK(path+"?since="+base, w.Mira)
	if list := result.Items("releases"); !result.B("since_on_main") || len(list) != 1 || list[0].S("name") != "v-second" {
		t.Fatalf("release history since %s: %v", base, result)
	}
	owner := w.FixtureToken("alice", "push")
	remote := w.URL + "/git/" + bt.Repo + ".git"
	if out, err := bt.GitHTTP(t, w.Work, "alice", owner, "push", "-q", remote, ":refs/tags/release/first"); err == nil ||
		!strings.Contains(out, "is a release tag") {
		t.Fatalf("previous release prefix became writable: %s (%v)", out, err)
	}
}

func TestCommitChecksExposeMainVerificationWithNoPullRequest(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	runner := bt.NewRunner(w, "commit-runner")
	initial := w.Git("rev-parse", "main")
	awaitVerification(w, initial, "passed")
	first := w.CommitChecks(initial)
	if first.S("sha") != initial || len(first.Items("checks")) != 0 || first.B("checks_expected") ||
		!first.B("run_registered") || first.S("verification", "mark") != "verified" {
		t.Fatalf("initial commit: %v", first)
	}
	tip := w.Land("setup", []bt.File{{Path: ciPipelineFile, Content: bt.Pipeline("test")}}, nil)
	if checks := w.CommitChecks(tip); !checks.B("checks_expected") || bt.Check(t, checks, "test").S("status") != "queued" {
		t.Fatalf("queued commit checks: %v", checks)
	}
	attempt := runner.NextClaim()
	if c := bt.Check(t, w.CommitChecks(tip), "test"); c.S("status") != "in_progress" || c.S("attempt_id") != attempt.S("attempt_id") {
		t.Fatalf("running commit check: %v", c)
	}
	finishAs(runner, t, attempt, "success")
	if c := bt.Check(t, w.CommitChecks(tip), "test"); c.S("status") != "completed" || c.S("conclusion") != "success" ||
		!strings.Contains(c.S("details_url"), "/jobs/att_") {
		t.Fatalf("completed commit check: %v", c)
	}
	for _, invalid := range []string{tip[:12], strings.Repeat("0", 40)} {
		w.Want(404, "GET", w.RepoPath()+"/commits/"+invalid+"/checks", w.Mira, nil)
	}
}

func TestPostMergeJobsRunAfterMainReceivesTheHead(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	runner := bt.NewRunner(w, "post-merge-runner")
	pipeline := bt.Pipeline("fast") + ciMark(bt.ArtifactPipeline("client-linux"), "post_merge", "client-linux")
	head := w.PushChange("feature", ciPipelineFile, pipeline)
	if w.CommitChecks(head).B("run_registered") {
		t.Fatal("a branch without a pull request registered a run")
	}
	pull := w.OpenPull("feature", []any{})
	n := numberOf(pull)
	fast := runner.ClaimHead(head)
	if fast.S("job", "name") != "fast" {
		t.Fatalf("PR claim: %v", fast)
	}
	finishAs(runner, t, fast, "success")
	skipped := bt.Check(t, w.Checks(n), "client-linux")
	if skipped.S("conclusion") != "skipped" || skipped.S("path_skip", "reason") != "post_merge" || !skipped.Null("runner") {
		t.Fatalf("post-merge job on PR: %v", skipped)
	}
	if log := w.OK(w.RepoPath()+"/jobs/"+skipped.S("attempt_id")+"/log", w.Mira); log.S("log") != "[guildbotics] skipped: post-merge only\n" {
		t.Fatalf("skip log: %v", log)
	}
	w.Want(200, "POST", w.PullPath(n)+"/merge", w.Owner, mergeInputFor(pull))
	release := runner.ClaimHead(head)
	if release.S("job", "name") != "client-linux" || !release.Null("reuse") {
		t.Fatalf("protected claim: %v", release)
	}
	finishAs(runner, t, release, "success")
	awaitVerification(w, head, "passed")
	report := w.Checks(n)
	if check := bt.Check(t, report.At("post_merge_checks"), "client-linux"); check.S("attempt_id") != release.S("attempt_id") ||
		check.S("conclusion") != "success" {
		t.Fatalf("post-merge check: %v", report)
	}
}

func TestMainVerifiesASquashCommitAndThePullShowsItsChecks(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	runner := bt.NewRunner(w, "squash-runner")
	head := w.PushChange("feature", ciPipelineFile, bt.Pipeline("fast"))
	pull := w.OpenPull("feature", []any{})
	n := numberOf(pull)
	finishAs(runner, t, runner.ClaimHead(head), "success")
	input := mergeInputFor(pull)
	input["method"] = "squash"
	squash := w.Want(200, "POST", w.PullPath(n)+"/merge", w.Owner, input).S("merge_sha")
	verified := runner.ClaimHead(squash)
	if verified.S("job", "name") != "fast" {
		t.Fatalf("main claim: %v", verified)
	}
	finishAs(runner, t, verified, "success")
	awaitVerification(w, squash, "passed")
	report := w.Checks(n)
	if report.S("post_merge_checks", "sha") != squash || report.S("head_sha") != head ||
		bt.Check(t, report.At("post_merge_checks"), "fast").S("attempt_id") != verified.S("attempt_id") {
		t.Fatalf("post-merge checks of the squash commit: %v", report)
	}
}

func TestPathSkippedHeadsLandAndMainRunsTheirJobs(t *testing.T) {
	t.Parallel()
	for _, auto := range []bool{false, true} {
		t.Run(fmt.Sprint(auto), func(t *testing.T) {
			w := bt.NewWorld(t, nil)
			runner := bt.NewRunner(w, "paths-runner")
			pipeline := ciMark(ciFiltered(), "required", "rust", "web", "always")
			base := w.Land("setup", []bt.File{{Path: ciPipelineFile, Content: pipeline}}, nil)
			if count := runner.Drain("success"); count != 3 {
				t.Fatalf("main ran %d checks, want 3", count)
			}
			awaitVerification(w, base, "passed")
			head := w.PushChange("docs", "notes.md", "documentation\n")
			pull := w.OpenPull("docs", []any{})
			n := numberOf(pull)
			for _, name := range []string{"rust", "web"} {
				c := bt.Check(t, w.Checks(n), name)
				if c.S("conclusion") != "skipped" || c.S("path_skip", "bases", 0, "merge_base") != base ||
					c.S("path_skip", "bases", 0, "base_sha") != base {
					t.Fatalf("%s: %v", name, c)
				}
				log := w.OK(w.RepoPath()+"/jobs/"+c.S("attempt_id")+"/log", w.Owner)
				if !strings.HasPrefix(log.S("log"), "[guildbotics] skipped: no file matching paths changed since "+base[:7]) {
					t.Fatalf("%s: %v", name, log)
				}
			}
			always := runner.ClaimHead(head)
			if always.S("job", "name") != "always" || runner.Claim() != nil {
				t.Fatal("path-filtered jobs reached the runner")
			}
			finishAs(runner, t, always, "skipped")
			if w.Blocker(n, "head_checks") == nil {
				t.Fatal("runner-supplied skip satisfied a required check")
			}
			w.Want(200, "POST", w.RepoPath()+"/jobs/"+always.S("attempt_id")+"/retry", w.Owner, map[string]any{})
			finishAs(runner, t, runner.ClaimHead(head), "success")
			if runner.Claim() != nil {
				t.Fatal("unexpected checks before merge")
			}
			if auto {
				repo := w.OK(w.RepoPath(), w.Owner)
				w.Want(200, "PATCH", w.RepoPath(), w.Owner, map[string]any{"revision": repo.N("revision"), "auto_land": true})
				bt.Eventually(t, "automatic merge", func() bool { return w.OK(w.PullPath(n), w.Owner).B("merged") })
			} else {
				w.Want(200, "POST", w.PullPath(n)+"/merge", w.Owner, mergeInputFor(pull))
			}
			merged := w.OK(w.PullPath(n), w.Owner)
			if merged.S("merge_sha") != head {
				t.Fatalf("merge did not fast-forward: %v", merged)
			}
			for range 2 {
				job := runner.ClaimHead(head)
				if name := job.S("job", "name"); name != "rust" && name != "web" {
					t.Fatalf("unexpected job after merge: %v", job)
				}
				finishAs(runner, t, job, "success")
			}
			awaitVerification(w, head, "passed")
		})
	}
}

func TestRestartPreservesTheRunningMainBatchAndRequeuesItsLease(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	runner := bt.NewRunner(w, "restart-runner")
	head := w.Land("setup", []bt.File{{Path: ciPipelineFile, Content: bt.Pipeline("test")}}, nil)
	old := runner.ClaimHead(head)
	before := awaitVerification(w, head, "running")
	w.Stop()
	bt.EditRecords(t, branvil.Layout(w.Data).DB(), store.CIAttempts, func(a map[string]any) {
		if a["id"] == old.S("attempt_id") && a["status"] == "in_progress" {
			a["lease_expires_at"] = "2000-01-01T00:00:00.000Z"
		}
	})
	w.Restart()
	runner = bt.RunnerAt(t, w.URL, runner.Token)
	next := runner.ClaimHead(head)
	after := awaitVerification(w, head, "running")
	if next.S("attempt_id") == old.S("attempt_id") || after.S("current", "started_at") != before.S("current", "started_at") {
		t.Fatalf("restart lost the batch: %v, attempt %v", after, next)
	}
	finishAs(runner, t, next, "success")
	awaitVerification(w, head, "passed")
}

func TestReleaseCommitRanges(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	path := w.RepoPath() + "/verification/commits?range="
	base := w.Git("rev-parse", "main")
	land := func(name string) string {
		sha := w.Land(name, []bt.File{{Path: "file", Content: name}}, nil)
		awaitVerification(w, sha, "passed")
		return sha
	}
	release := func(sha string) {
		view := w.Want(200, "POST", w.RepoPath()+"/releases", w.Owner, map[string]any{"sha": sha})
		if !view.Items("releases")[0].B("has_other_commits") {
			t.Fatal(view)
		}
	}
	first := land("first")
	release(first)
	if rows := w.OK(path+first, w.Mira).Items("items"); len(rows) != 1 || rows[0].S("sha") != base {
		t.Fatal(rows)
	}
	middle := land("middle")
	last := land("last")
	head := land("head")
	page := w.OK(path+"unreleased&limit=1", w.Mira)
	cursor := page.S("next_cursor")
	if page.Items("items")[0].S("sha") != head || cursor == "" {
		t.Fatal(page)
	}
	w.Want(400, "GET", path+first+"&cursor="+cursor, w.Mira, nil)
	release(head)
	if rows := w.OK(path+"unreleased", w.Mira).Items("items"); len(rows) != 0 {
		t.Fatal(rows)
	}
	page = w.OK(path+head+"&limit=1", w.Mira)
	if page.Items("items")[0].S("sha") != last {
		t.Fatal(page)
	}
	page = w.OK(path+head+"&cursor="+page.S("next_cursor"), w.Mira)
	if rows := page.Items("items"); len(rows) != 1 || rows[0].S("sha") != middle {
		t.Fatal(page)
	}
}

func TestActiveMergesFollowMainVerification(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	runner := bt.NewRunner(w, "main-builder")
	spare := bt.NewRunner(w, "pull-builder")
	merge := func(branch string) string {
		t.Helper()
		w.PushChange(branch, ciPipelineFile, ciMark(bt.Pipeline("fast"), "post_merge", "fast")+"\n# "+branch)
		p := w.OpenPull(branch, []any{})
		return w.Want(200, "POST", w.PullPath(numberOf(p))+"/merge", w.Owner, mergeInputFor(p)).S("merge_sha")
	}
	active := func(want string) {
		t.Helper()
		rows := w.OK(w.RepoPath()+"/pulls?state=open&post_merge=active&sort=readiness", w.Owner).Items("items")
		var got []string
		for _, row := range rows {
			got = append(got, row.S("head")+"="+row.S("post_merge_status"))
		}
		if strings.Join(got, " ") != want {
			t.Fatalf("active merges: %v, want %s", got, want)
		}
	}
	a := runner.ClaimHead(merge("a"))
	active("a=pending")
	w.PushChange("c", "feature.txt", "work before B")
	w.Git("checkout", "-q", "a")
	b := merge("b")
	active("b=pending a=pending")
	// C fast-forwards main after incorporating B through its second parent.
	w.Git("checkout", "-q", "c")
	w.Git("merge", "-q", "--no-edit", b)
	c := merge("c")
	active("c=pending b=pending a=pending")
	if w.Checks(2).S("post_merge_checks", "verification", "mark") != "waiting" {
		t.Fatal("B should be waiting")
	}
	finishAs(runner, t, a, "success")
	batch := runner.ClaimHead(c)
	active("c=pending b=pending")
	if w.Checks(2).S("post_merge_checks", "verification", "covered_by", "sha") != c {
		t.Fatal("C should cover B")
	}
	d := merge("d")
	active("d=pending c=pending b=pending")
	finishAs(runner, t, batch, "success")
	first := runner.ClaimHead(d)
	active("d=pending")
	merge("e")
	f := merge("f")
	finishAs(runner, t, first, "success")
	failed := runner.ClaimHead(f)
	g := merge("g")
	for i := range 4 {
		worker := []*bt.Runner{runner, spare}[i%2]
		if i > 0 {
			failed = worker.ClaimHead(f)
		}
		finishAs(worker, t, failed, "failure")
	}
	next := runner.ClaimHead(g)
	active("g=pending f=failing e=failing")
	if w.Checks(5).S("post_merge_checks", "status") != "failing" {
		t.Fatal("E should show the failed batch")
	}
	finishAs(runner, t, next, "success")
	awaitVerification(w, g, "passed")
	active("")
	for _, n := range []uint64{2, 3, 7} {
		if w.Checks(n).S("post_merge_checks", "status") != "passing" {
			t.Errorf("PR %d lost its successful status", n)
		}
	}
	if w.Checks(2).S("post_merge_checks", "verification", "covered_by", "sha") != c {
		t.Fatal("B lost the successful verification by C")
	}
	if w.Checks(5).S("post_merge_checks", "verification", "covered_by", "sha") != f || w.Checks(6).S("post_merge_checks", "verification", "mark") != "failed" {
		t.Fatal("lost failed verification history")
	}
	for _, n := range []uint64{5, 6} {
		post := w.Checks(n).At("post_merge_checks")
		if !post.Null("status") {
			t.Errorf("PR %d still active after G: %s", n, post.S("status"))
		}
	}
}
