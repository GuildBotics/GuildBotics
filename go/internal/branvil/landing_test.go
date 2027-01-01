package branvil_test

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/branvil/store"
)

func mergeInputFor(p branviltest.J) map[string]any {
	return map[string]any{"expected_head": p.S("head_sha"), "expected_base": p.S("base_sha")}
}

func landPath(w *branviltest.World, n int) string {
	return fmt.Sprintf("%s/pulls/%d", w.RepoPath(), n)
}

func landingCodes(items []branviltest.J) []string {
	out := make([]string, 0, len(items))
	for _, item := range items {
		out = append(out, item.S("code"))
	}
	return out
}

func TestOwnerMergesReviewedHeadsAfterTheBaseAdvances(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	parent := w.Ticket("parent")
	child := w.Ticket("child")
	w.Want(200, "PATCH", w.RepoPath()+"/tickets/2", w.Mira, map[string]any{"parent": parent.S("url")})
	w.Want(200, "PATCH", w.RepoPath(), w.Owner, map[string]any{"required_approvals": 1, "revision": 2})
	link := func(t branviltest.J) any { return map[string]any{"url": t.S("url"), "closes": true} }
	var heads []string
	for i := 1; i <= 3; i++ {
		branch := fmt.Sprintf("topic-%d", i)
		w.Git("checkout", "-q", "main")
		head := w.PushChange(branch, branch+".txt", branch)
		heads = append(heads, head)
		links := []any{}
		if i == 1 {
			links = []any{link(parent)}
		}
		if i == 3 {
			links = []any{link(parent), link(child)}
		}
		w.OpenPull(branch, links)
		w.Want(201, "POST", landPath(w, i)+"/reviews", w.Rowan, map[string]any{"verdict": "approve", "commit": head})
	}
	for i, head := range heads {
		path := landPath(w, i+1)
		pull := w.OK(path, w.Mira)
		if pull.S("landing", "next") != "owner_merge" || !slices.Contains(landingCodes(pull.Items("landing", "met")), "approvals") {
			t.Fatalf("reviewed pull %d not ready: %s", i+1, pull.String())
		}
		input := mergeInputFor(pull)
		status, v := w.Post(path+"/merge", w.Mira, input)
		branviltest.WantError(t, status, v, 403, "forbidden", "agent merge")
		if i > 0 {
			stale := mergeInputFor(pull)
			stale["expected_base"] = heads[0]
			if i == 2 {
				status, v = w.Post(path+"/merge", w.Owner, stale)
				branviltest.WantError(t, status, v, 409, "base_moved", "stale base")
			}
		}
		merged := w.Want(200, "POST", path+"/merge", w.Owner, input)
		if !merged.B("merged") || merged.S("head_sha") != head || !merged.Null("landing") {
			t.Errorf("merge %d: %s", i+1, merged.String())
		}
		if i == 0 && w.OK(w.RepoPath()+"/tickets/1", w.Mira).S("state") != "open" {
			t.Error("a merge completed the parent while its child was open")
		}
		if i == 0 && merged.S("merge_sha") != head {
			t.Errorf("fast-forward created a new commit")
		}
		if i > 0 {
			meta := w.OK(w.RepoPath()+"/commits/"+merged.S("merge_sha"), w.Mira)
			if len(meta.Items("parents")) != 2 || meta.S("parents", 0) != pull.S("base_sha") || meta.S("parents", 1) != head {
				t.Errorf("merge parents: %s", meta.String())
			}
		}
		if status, _ := w.Get(fmt.Sprintf("%s/branches/topic-%d", w.RepoPath(), i+1), w.Mira); status != 404 {
			t.Errorf("topic branch retained: %d", status)
		}
	}
	for n := range 2 {
		if ticket := w.OK(fmt.Sprintf("%s/tickets/%d", w.RepoPath(), n+1), w.Mira); ticket.S("state") != "closed" || ticket.S("lane") != "done" {
			t.Errorf("linked ticket: %s", ticket.String())
		}
	}
}

// ownerPulls are the counts of the workspace acme, by repository.
func ownerPulls(w *branviltest.World) map[string]float64 {
	w.T.Helper()
	counts := map[string]float64{}
	for _, item := range w.OK("/workspaces/acme/owner-pulls", w.Owner).Items("items") {
		counts[item.S("repository")] = item.N("count")
	}
	return counts
}

func TestOwnerPullsCountOnlyWhatWaitsOnTheOwner(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	w.Want(201, "POST", "/repos", w.Owner, map[string]any{"path": archiveOther, "default_branch": "main"})
	w.Want(201, "POST", "/workspaces", w.Owner, map[string]any{"name": "elsewhere"})
	w.Want(201, "POST", "/repos", w.Owner, map[string]any{"path": "elsewhere/demo", "default_branch": "main"})
	requireApprovals(w, 1)
	for i, branch := range []string{"ready", "unapproved", "draft"} {
		w.Git("checkout", "-q", "main")
		head := w.PushChange(branch, branch+".txt", branch)
		w.Want(201, "POST", w.RepoPath()+"/pulls", w.Mira, map[string]any{"head": branch, "title": branch, "draft": branch == "draft"})
		if branch != "unapproved" {
			approve(w, landPath(w, i+1), w.Rowan, head)
		}
	}
	want := func(when string, counts map[string]float64) {
		t.Helper()
		if got := ownerPulls(w); !maps.Equal(got, counts) {
			t.Errorf("%s: %v, want %v", when, got, counts)
		}
	}
	want("one pull ready to merge", map[string]float64{branviltest.Repo: 1, archiveOther: 0})
	status, v := w.Get("/workspaces/acme/owner-pulls", w.Mira)
	branviltest.WantError(t, status, v, 403, "forbidden", "a member's read")

	archiveSet(w, branviltest.Repo, true)
	want("archived", map[string]float64{archiveOther: 0})
	archiveSet(w, branviltest.Repo, false)

	// Git that cannot be read is a failure, not a count of zero.
	dir := branvil.Layout(w.Data).RepoDir(branviltest.Repo)
	if err := os.Rename(dir, dir+".away"); err != nil {
		t.Fatal(err)
	}
	w.Want(500, "GET", "/workspaces/acme/owner-pulls", w.Owner, nil)
	if err := os.Rename(dir+".away", dir); err != nil {
		t.Fatal(err)
	}

	w.Want(200, "POST", landPath(w, 1)+"/merge", w.Owner, mergeInputFor(w.OK(landPath(w, 1), w.Owner)))
	want("merged", map[string]float64{branviltest.Repo: 0, archiveOther: 0})
}

func TestLandingBlocksUnansweredStatementsUntilTheAuthorAnswers(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	head := w.PushChange("feature", "f.txt", "one")
	w.OpenPull("feature", []any{})
	path := landPath(w, 1)
	w.Want(201, "POST", path+"/reviews", w.Rowan, map[string]any{"verdict": "approve", "commit": head, "body": "Please confirm the input."})
	pull := w.OK(path, w.Mira)
	if !slices.Contains(landingCodes(pull.Items("landing", "blockers")), "unanswered") {
		t.Fatalf("a statement did not hold the merge: %s", pull.String())
	}
	w.Want(409, "POST", path+"/merge", w.Owner, mergeInputFor(pull))
	w.Want(201, "POST", path+"/comments", w.Mira, map[string]any{"body": "Confirmed."})
	pull = w.OK(path, w.Mira)
	if pull.S("landing", "next") != "owner_merge" || !slices.Contains(landingCodes(pull.Items("landing", "met")), "unanswered") {
		t.Fatalf("answer did not unblock landing: %s", pull.String())
	}
	w.Want(200, "POST", path+"/merge", w.Owner, mergeInputFor(pull))
}

func TestLandingOfInteractiveWorkAlsoWaitsForTheAuthorsAnswer(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	parent := w.Want(201, "POST", w.RepoPath()+"/tickets", w.Mira, map[string]any{"title": "Pair on it", "interactive": true})
	child := w.Want(201, "POST", w.RepoPath()+"/tickets", w.Mira, map[string]any{"title": "A part", "parent": parent.S("url")})
	head := w.PushChange("feature", "f.txt", "one")
	w.OpenPull("feature", []any{map[string]any{"url": child.S("url"), "closes": true}})
	path := landPath(w, 1)
	w.Want(201, "POST", path+"/reviews", w.Rowan, map[string]any{"verdict": "approve", "commit": head, "body": "Please confirm the input."})
	pull := w.OK(path, w.Mira)
	if len(pull.Items("unanswered")) != 1 {
		t.Fatalf("the approval's statement does not await an answer: %s", pull.String())
	}
	w.Want(409, "POST", path+"/merge", w.Owner, mergeInputFor(pull))
	w.Want(201, "POST", path+"/comments", w.Mira, map[string]any{"body": "Confirmed."})
	w.Want(200, "POST", path+"/merge", w.Owner, mergeInputFor(w.OK(path, w.Mira)))
}

func TestLandingReportsConflictsOncePerHeadAndRefusesTheMerge(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	w.PushChange("feature", "README.md", "feature")
	w.Git("checkout", "-q", "main")
	w.PushChange("advance", "README.md", "base")
	w.OpenPull("advance", []any{})
	w.Want(200, "POST", landPath(w, 1)+"/merge", w.Owner, mergeInputFor(w.OK(landPath(w, 1), w.Owner)))
	w.OpenPull("feature", []any{})
	path := landPath(w, 2)
	waitForLanding(t, w, func() bool { return w.OK(path, w.Mira).S("landing", "told", 0) == "conflict" })
	pull := w.OK(path, w.Mira)
	if pull.S("landing", "conflicts", 0) != "README.md" || !slices.Contains(landingCodes(pull.Items("landing", "blockers")), "conflict") {
		t.Fatalf("missing conflict path: %s", pull.String())
	}
	status, v := w.Post(path+"/merge", w.Owner, mergeInputFor(pull))
	if status != 409 || !strings.Contains((branviltest.J{V: v}).S("error", "message"), "conflict") {
		t.Fatalf("conflict merge: %d %v", status, v)
	}
	w.PushChange("feature", "f.txt", "new head")
	waitForLanding(t, w, func() bool { return len(w.OK(path+"/comments", w.Mira).Items("items")) == 2 })
}

func TestDraftOnlyLandsAutomaticallyWhenMarkedReady(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	w.Want(200, "PATCH", w.RepoPath(), w.Owner, map[string]any{"auto_land": true, "revision": 2})
	head := w.PushChange("feature", "f.txt", "one")
	w.Want(201, "POST", w.RepoPath()+"/pulls", w.Mira, map[string]any{"head": "feature", "title": "Feature", "draft": true})
	path := landPath(w, 1)
	pull := w.OK(path, w.Mira)
	if !slices.Contains(landingCodes(pull.Items("landing", "blockers")), "draft") {
		t.Fatalf("draft: %s", pull.String())
	}
	w.Want(200, "PATCH", path, w.Owner, map[string]any{"draft": false})
	waitForLanding(t, w, func() bool { return w.OK(path, w.Mira).S("merge_sha") == head })
	w.Restart()
	if p := w.OK(path, w.Mira); !p.B("merged") || p.S("merge_sha") != head {
		t.Errorf("restored autoland: %s", p.String())
	}
}

func TestRemovedLandingRoutesReturnNotFound(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	for _, path := range []string{w.RepoPath() + "/queue", w.RepoPath() + "/landing", landPath(w, 1) + "/landing/resume"} {
		for _, method := range []string{"GET", "POST"} {
			w.Want(404, method, path, w.Owner, nil)
		}
	}
}

func waitForLanding(t *testing.T, w *branviltest.World, condition func() bool) {
	t.Helper()
	events := w.Service.Events.Subscribe()
	defer events.Cancel()
	// Subscribe before reading so a change between the read and the wait is queued.
	for !condition() {
		if _, ok := events.Next(t.Context()); !ok {
			t.Fatal("landing events ended before the expected state")
		}
	}
}

func TestMergeKeepsAHeadUsedByAnotherOpenPull(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	w.PushTo(branviltest.Repo, "main:refs/heads/other-base")
	sha := w.PushChange("feature", "f.txt", "one")
	w.OpenPull("feature", []any{})
	w.Want(201, "POST", w.RepoPath()+"/pulls", w.Mira, map[string]any{"head": "feature", "base": "other-base", "title": "Other base"})
	path := landPath(w, 1)
	w.Want(200, "POST", path+"/merge", w.Owner, mergeInputFor(w.OK(path, w.Owner)))
	if got := w.OK(w.RepoPath()+"/branches/feature", w.Mira).S("sha"); got != sha {
		t.Errorf("the other pull's head moved: %s, want %s", got, sha)
	}
	path = landPath(w, 2)
	w.Want(200, "POST", path+"/merge", w.Owner, mergeInputFor(w.OK(path, w.Owner)))
	if status, _ := w.Get(w.RepoPath()+"/branches/feature", w.Mira); status != 404 {
		t.Errorf("unused merged head remains: %d", status)
	}
}

func TestOnlyTheOwnerEnablesAutolandAndStartupFindsWaitingWork(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	w.Want(403, "PATCH", w.RepoPath(), w.Mira, map[string]any{"auto_land": true, "revision": 2})
	w.PushChange("feature", "f.txt", "one")
	w.OpenPull("feature", []any{})
	w.Stop()
	branviltest.EditRecords(t, branvil.Layout(w.Data).DB(), store.Repos, func(repo map[string]any) {
		repo["auto_land"] = true
	})
	w.Restart()
	waitForLanding(t, w, func() bool { return w.OK(landPath(w, 1), w.Mira).B("merged") })
}

func TestOwnerMergesOrSquashesAHeadAndKeepsTheMergedHead(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	ticket := w.Ticket("squashed")
	bare := branvil.Layout(w.Data).RepoDir(branviltest.Repo)
	// Each head starts from the first main, which the base passes before
	// each merge, so no merge is a fast-forward.
	w.PushChange("merged", "m.txt", "merged\n")
	w.Git("checkout", "-q", "main")
	w.PushChange("squashed", "s.txt", "squashed\n")
	w.Git("-c", "user.name=Rowan", "-c", "user.email=rowan@guildbotics.local", "commit", "-q", "--allow-empty", "-m", "note")
	w.PushTo(branviltest.Repo, "+HEAD:refs/heads/squashed")
	w.Git("checkout", "-q", "main")
	w.PushChange("advance", "a.txt", "advance\n")
	w.OpenPull("advance", []any{})
	w.Want(200, "POST", landPath(w, 1)+"/merge", w.Owner, mergeInputFor(w.OK(landPath(w, 1), w.Owner)))
	w.OpenPull("merged", []any{})
	w.OpenPull("squashed", []any{map[string]any{"url": ticket.S("url"), "closes": true}})
	// A body longer than Linux allows one argument still lands whole.
	body := strings.Repeat("body ", 30_000)
	w.Want(200, "PATCH", landPath(w, 3), w.Mira, map[string]any{"body": body})

	for i, method := range []string{"merge", "squash"} {
		n := i + 2
		path := landPath(w, n)
		pull := w.OK(path, w.Owner)
		input := mergeInputFor(pull)
		input["method"] = method
		merged := w.Want(200, "POST", path+"/merge", w.Owner, input)
		head, base, sha := pull.S("head_sha"), pull.S("base_sha"), merged.S("merge_sha")
		if !merged.B("merged") || merged.S("head_sha") != head || sha == head {
			t.Fatalf("%s: %s", method, merged.String())
		}
		commit := w.OK(w.RepoPath()+"/commits/"+sha, w.Mira)
		parents := []string{base, head}
		if method == "squash" {
			parents = []string{base}
			want := "PR squashed (!3)\n\n" + strings.TrimSpace(body) + "\n\nCloses " + ticket.S("url") + "\n\nCo-authored-by: Rowan <rowan@guildbotics.local>"
			if strings.TrimSpace(commit.S("message")) != want || commit.S("author") != "Test" {
				t.Errorf("squash commit: %s", commit.String())
			}
		}
		if !slices.Equal(stringsOf(commit.Items("parents")), parents) {
			t.Errorf("%s parents: %s, want %v", method, commit.String(), parents)
		}
		w.SyncMain()
		if got, want := w.Git("rev-parse", sha+"^{tree}"), w.Git("merge-tree", "--write-tree", base, head); got != want {
			t.Errorf("%s tree %s, want the merge of head into base %s", method, got, want)
		}
		if w.Git("rev-parse", "main") != sha {
			t.Errorf("%s: main is not the merge", method)
		}
		if got, err := branviltest.Git(t, bare, "rev-parse", fmt.Sprintf("refs/branvil/merged/%d", n)); err != nil || got != head {
			t.Errorf("%s merged head ref: %q %v", method, got, err)
		}
		files := w.OK(path+"/files", w.Mira).Items("items")
		commits := w.OK(path+"/commits", w.Mira).Items("items")
		if len(files) != 1 || !slices.Contains(stringsOf(commits, "sha"), head) {
			t.Errorf("%s reads after merge: %v %v", method, files, commits)
		}
	}
	if w.OK(w.RepoPath()+"/tickets/1", w.Mira).S("state") != "closed" {
		t.Error("the squash did not close its ticket")
	}
	pull := w.OK(landPath(w, 2), w.Owner)
	status, v := w.Post(landPath(w, 2)+"/merge", w.Owner, map[string]any{
		"expected_head": pull.S("head_sha"), "expected_base": pull.S("base_sha"), "method": "rebase"})
	branviltest.WantError(t, status, v, 400, "invalid", "unknown method")
}

// stringsOf are the strings of items, or of each item's field at path.
func stringsOf(items []branviltest.J, path ...any) []string {
	out := make([]string, 0, len(items))
	for _, item := range items {
		out = append(out, item.S(path...))
	}
	return out
}
