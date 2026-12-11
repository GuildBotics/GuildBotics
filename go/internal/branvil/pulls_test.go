package branvil_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
)

// prPulls is the API path of the world's repository's pull requests.
func prPulls(w *branviltest.World) string { return w.RepoPath() + "/pulls" }

// prStrings are the strings of the array at j, nil when it is empty.
func prStrings(j branviltest.J) []string {
	var out []string
	for _, item := range j.Items() {
		out = append(out, item.S())
	}
	return out
}

func TestConcurrentCreatesOfOneHeadAndBaseMakeOnePullRequest(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	w.PushChange("feature", "f.txt", "one")
	type result struct {
		status int
		body   branviltest.J
		err    error
	}
	results := make([]result, 8)
	var wg sync.WaitGroup
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			data, _ := json.Marshal(map[string]any{"head": "feature", "title": fmt.Sprintf("try %d", i)})
			req, err := http.NewRequest("POST", w.URL+branvil.APIPrefix+prPulls(w), bytes.NewReader(data))
			if err != nil {
				results[i].err = err
				return
			}
			req.Header.Set("Authorization", "Bearer "+w.Mira)
			req.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				results[i].err = err
				return
			}
			defer resp.Body.Close()
			var v any
			results[i].status, results[i].err = resp.StatusCode, json.NewDecoder(resp.Body).Decode(&v)
			results[i].body = branviltest.J{V: v}
		}()
	}
	wg.Wait()
	created := 0
	var numbers []float64
	for _, r := range results {
		if r.err != nil {
			t.Fatal(r.err)
		}
		switch r.status {
		case 201:
			created++
			if !r.body.B("created") {
				t.Errorf("201 not created: %v", r.body)
			}
		case 200:
			if r.body.At("created").V != false {
				t.Errorf("200 created: %v", r.body)
			}
		default:
			t.Fatalf("unexpected %d: %v", r.status, r.body)
		}
		numbers = append(numbers, r.body.N("pull", "number"))
	}
	if created != 1 {
		t.Errorf("created %d pull requests", created)
	}
	for _, n := range numbers {
		if n != numbers[0] {
			t.Errorf("numbers differ: %v", numbers)
		}
	}
	open := w.OK(prPulls(w)+"?state=open&head=feature", w.Mira)
	if len(open.Items("items")) != 1 {
		t.Errorf("open: %v", open)
	}
	first := fmt.Sprintf("%s/%d", prPulls(w), int(numbers[0]))
	w.Want(200, "POST", first+"/close", w.Mira, map[string]any{})
	replacement := w.OpenPull("feature", []any{})
	if replacement.N("number") == numbers[0] {
		t.Errorf("the replacement reused number %v", numbers[0])
	}
	status, v := w.Post(first+"/reopen", w.Mira, map[string]any{})
	branviltest.WantError(t, status, v, 409, "conflict", "reopen with another open pull")
}

func TestReviewsAndInlineCommentsOnAMovedHeadWriteNothing(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	old := w.PushChange("feature", "f.txt", "one\n")
	p := w.OpenPull("feature", []any{})
	if p.S("head_sha") != old {
		t.Errorf("head_sha %q, not %q", p.S("head_sha"), old)
	}
	newHead := w.PushChange("feature", "f.txt", "one\ntwo\n")
	if old == newHead {
		t.Fatal("the head did not move")
	}
	base := fmt.Sprintf("%s/%d", prPulls(w), int(p.N("number")))
	reviews := base + "/reviews"
	inline := base + "/inline-comments"

	status, v := w.Post(reviews, w.Rowan, map[string]any{"verdict": "approve", "body": "ok", "commit": old})
	branviltest.WantError(t, status, v, 409, "head_moved", "review on the old head")
	status, v = w.Post(inline, w.Rowan, map[string]any{"body": "here", "commit": old, "path": "f.txt", "line": 1, "side": "RIGHT"})
	branviltest.WantError(t, status, v, 409, "head_moved", "inline comment on the old head")
	for _, c := range []struct {
		field string
		value any
	}{{"body", " "}, {"side", "CENTER"}, {"start_line", 2}} {
		input := map[string]any{"body": "here", "commit": newHead, "path": "f.txt", "line": 1, "side": "RIGHT"}
		input[c.field] = c.value
		status, v := w.Post(inline, w.Rowan, input)
		branviltest.WantError(t, status, v, 400, "invalid", c.field)
	}
	status, v = w.Post(reviews, w.Rowan, map[string]any{"verdict": "unknown", "commit": newHead})
	branviltest.WantError(t, status, v, 400, "invalid", "unsupported verdict")
	activity := w.OK(base+"/activity", w.Rowan)
	if !reflect.DeepEqual(activity.At("reviews").V, []any{}) || !reflect.DeepEqual(activity.At("threads").V, []any{}) {
		t.Errorf("refused entries were written: %v", activity)
	}

	// On the current head both are recorded.
	w.Want(201, "POST", reviews, w.Rowan, map[string]any{"verdict": "approve", "body": "ok", "commit": newHead})
	root := w.Want(201, "POST", inline, w.Rowan, map[string]any{"body": "here", "commit": newHead, "path": "f.txt", "line": 2, "side": "RIGHT"})
	if !root.Null("reply_to_id") {
		t.Errorf("a root replies: %v", root)
	}
	status, v = w.Put(base+"/reviewers/mira", w.Mira, map[string]any{})
	branviltest.WantError(t, status, v, 400, "invalid", "author as reviewer")
	// The author's own comment is recorded.
	w.Want(201, "POST", reviews, w.Mira, map[string]any{"verdict": "comment", "commit": newHead})
	// A path the pull request does not change is refused.
	if status, v := w.Post(inline, w.Rowan, map[string]any{"body": "x", "commit": newHead, "path": "README.md", "line": 1, "side": "RIGHT"}); status != 400 {
		t.Errorf("an unchanged path: %d %v", status, v)
	}

	// Replies and resolution; a later push makes the thread outdated.
	rootID := root.S("id")
	replies := base + "/threads/" + rootID + "/replies"
	status, v = w.Post(replies, w.Mira, map[string]any{"body": " "})
	branviltest.WantError(t, status, v, 400, "invalid", "blank reply")
	reply := w.Want(201, "POST", replies, w.Mira, map[string]any{"body": "fixed"})
	if reply.S("reply_to_id") != rootID {
		t.Errorf("reply: %v", reply)
	}
	// A reply id does not root a thread.
	if status, v := w.Post(base+"/threads/"+reply.S("id")+"/replies", w.Mira, map[string]any{"body": "x"}); status != 404 {
		t.Errorf("a reply rooted a thread: %d %v", status, v)
	}
	resolved := w.Want(200, "PUT", base+"/threads/"+rootID+"/resolved", w.Rowan, map[string]any{"resolved": true})
	if !resolved.B("resolved") {
		t.Errorf("resolved: %v", resolved)
	}
	w.PushChange("feature", "f.txt", "one\ntwo\nthree\n")
	threads := w.OK(base+"/threads", w.Rowan)
	if !threads.B("items", 0, "outdated") || len(threads.Items("items", 0, "comments")) != 2 {
		t.Errorf("threads after a push: %v", threads)
	}
	current := w.OK(base, w.Rowan)
	w.Want(200, "POST", base+"/close", w.Mira, map[string]any{})
	status, v = w.Post(reviews, w.Rowan, map[string]any{"verdict": "comment", "commit": current.S("head_sha")})
	branviltest.WantError(t, status, v, 409, "conflict", "review on a closed pull")
}

func TestEntryIdsBelongToTheirPullRequest(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	w.PushChange("one", "a.txt", "a")
	w.Git("checkout", "-q", "main")
	w.PushChange("two", "b.txt", "b")
	p1 := w.OpenPull("one", []any{})
	p2 := w.OpenPull("two", []any{})
	b1 := fmt.Sprintf("%s/%d", prPulls(w), int(p1.N("number")))
	b2 := fmt.Sprintf("%s/%d", prPulls(w), int(p2.N("number")))
	c := w.Want(201, "POST", b1+"/comments", w.Rowan, map[string]any{"body": "c"})
	r := w.Want(201, "POST", b1+"/reviews", w.Rowan, map[string]any{"verdict": "comment", "body": "r", "commit": p1.S("head_sha")})
	i := w.Want(201, "POST", b1+"/inline-comments", w.Rowan,
		map[string]any{"body": "i", "commit": p1.S("head_sha"), "path": "a.txt", "line": 1, "side": "RIGHT"})
	ids := []string{c.S("id"), r.S("id"), i.S("id")}
	for _, id := range ids {
		if status, v := w.Post(b2+"/reactions", w.Mira, map[string]any{"target_id": id, "reaction": "ack"}); status != 404 {
			t.Errorf("a reaction on another pull request's %s: %d %v", id, status, v)
		}
		w.Want(200, "POST", b1+"/reactions", w.Mira, map[string]any{"target_id": id, "reaction": "agree"})
	}
	if status, v := w.Post(b2+"/threads/"+i.S("id")+"/replies", w.Mira, map[string]any{"body": "x"}); status != 404 {
		t.Errorf("a reply on another pull request's thread: %d %v", status, v)
	}
	// Taking a reaction back works on every kind of entry, and only on this pull request's.
	for _, id := range []string{c.S("id"), i.S("id")} {
		if status, v := w.Call("DELETE", b2+"/reactions", w.Mira, map[string]any{"target_id": id, "reaction": "agree"}); status != 404 {
			t.Errorf("took back %s on another pull request: %d %v", id, status, v)
		}
	}
	w.Want(204, "DELETE", b1+"/reactions", w.Mira, map[string]any{"target_id": r.S("id"), "reaction": "agree"})
	activity := w.OK(b1+"/activity", w.Mira)
	if !reflect.DeepEqual(activity.At("reviews", 0, "reactions").V, []any{}) {
		t.Errorf("the review's reaction stayed: %v", activity)
	}
	for _, id := range []string{c.S("id"), i.S("id")} {
		w.Want(204, "DELETE", b1+"/reactions", w.Mira, map[string]any{"target_id": id, "reaction": "agree"})
	}
	activity = w.OK(b1+"/activity", w.Mira)
	if !reflect.DeepEqual(activity.At("comments", 0, "reactions").V, []any{}) ||
		!reflect.DeepEqual(activity.At("threads", 0, "comments", 0, "reactions").V, []any{}) {
		t.Errorf("reactions stayed: %v", activity)
	}
	for _, id := range ids {
		w.Want(200, "POST", b1+"/reactions", w.Mira, map[string]any{"target_id": id, "reaction": "agree"})
	}
	activity = w.OK(b1+"/activity", w.Mira)
	for _, at := range [][]any{{"comments", 0}, {"reviews", 0}, {"threads", 0, "comments", 0}} {
		if got := activity.At(at...).S("reactions", 0, "reaction"); got != "agree" {
			t.Errorf("%v: %q", at, got)
		}
	}
	// A runner sees no pull request.
	runner := w.Member(w.Owner, "runner1", "runner")
	if status, _ := w.Get(b1, runner); status != 403 {
		t.Errorf("a runner read a pull request: %d", status)
	}
}

func TestPatrolFilesLinksAndDraftRules(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	mia := w.Member(w.Owner, "mia", "agent")
	ticket := w.Ticket("Link me")
	w.PushChange("feature", "f.txt", "one\n")
	if err := os.WriteFile(filepath.Join(w.Work, "bin.dat"), []byte{0, 159, 146, 150, 0, 1}, 0o600); err != nil {
		t.Fatal(err)
	}
	w.Git("add", "bin.dat")
	w.Git("commit", "-qm", "binary")
	w.Git("push", "-q", branvil.Layout(w.Data).RepoDir(branviltest.Repo), "HEAD:refs/heads/feature")
	collection := prPulls(w)
	for _, c := range []struct {
		head   string
		status int
		code   string
	}{{"branch name", 400, "invalid"}, {"main", 400, "invalid"}, {"missing-branch", 404, "not_found"}} {
		status, v := w.Post(collection, w.Mira, map[string]any{"head": c.head, "title": "Feature"})
		branviltest.WantError(t, status, v, c.status, c.code, c.head)
	}
	tooLong := "https://example.invalid/" + strings.Repeat("a", 2048)
	for _, c := range []struct {
		field string
		value any
		code  string
	}{
		{"tickets", []any{map[string]any{"url": tooLong}}, "invalid"},
		{"public_text", map[string]any{"title": "First\nSecond", "body": "Body"}, "public_title_invalid"},
	} {
		input := map[string]any{"head": "feature", "title": "Feature"}
		input[c.field] = c.value
		status, v := w.Post(collection, w.Mira, input)
		branviltest.WantError(t, status, v, 400, c.code, c.field)
	}
	if items := w.OK(collection, w.Mira).At("items").V; !reflect.DeepEqual(items, []any{}) {
		t.Errorf("a refused pull request was written: %v", items)
	}
	status, v := w.Get(collection+"?state=unknown", w.Mira)
	branviltest.WantError(t, status, v, 400, "invalid", "state=unknown")

	// A foreign ticket cannot be closed; a missing ticket of ours is 404.
	status, v = w.Post(collection, w.Mira, map[string]any{"head": "feature", "title": "x",
		"tickets": []any{map[string]any{"url": "https://example.com/t/1", "closes": true}}})
	branviltest.WantError(t, status, v, 422, "closes_foreign", "a foreign ticket closed")
	for _, key := range []string{"99", "01"} {
		status, v := w.Post(collection, w.Mira, map[string]any{"head": "feature", "title": "x",
			"tickets": []any{map[string]any{"url": w.URL + "/workspaces/acme/repos/demo/tickets/" + key, "closes": false}}})
		if status != 404 {
			t.Errorf("ticket %s: %d %v", key, status, v)
		}
	}
	// A ticket of another repository is a reference: it cannot be closed.
	w.Want(201, "POST", "/repos", w.Owner, map[string]any{"path": "acme/other"})
	other := w.Want(201, "POST", "/repos/"+branviltest.Encode("acme/other")+"/tickets", w.Mira, map[string]any{"title": "There"})
	status, v = w.Post(collection, w.Mira, map[string]any{"head": "feature", "title": "x",
		"tickets": []any{map[string]any{"url": other.S("url"), "closes": true}}})
	branviltest.WantError(t, status, v, 422, "closes_foreign", "another repository's ticket closed")
	p := w.OpenPull("feature", []any{
		map[string]any{"url": ticket.S("url"), "closes": true},
		map[string]any{"url": "https://example.com/t/1", "closes": false},
	})
	n := int(p.N("number"))
	if p.S("label") != fmt.Sprintf("!%d", n) || p.N("changed_files") != 2 || p.S("ready_at") == "" {
		t.Errorf("the pull request: %v", p)
	}
	base := fmt.Sprintf("%s/%d", collection, n)

	// A body change keeps the links; the ticket lists the pull request.
	patched := w.Want(200, "PATCH", base, w.Mira, map[string]any{"body": "new body"})
	if len(patched.Items("tickets")) != 2 {
		t.Errorf("links after a body change: %v", patched)
	}
	linked := w.OK(w.RepoPath()+"/tickets/1/pulls", w.Mira)
	if !linked.B("items", 0, "closes") || linked.S("items", 0, "label") != fmt.Sprintf("!%d", n) {
		t.Errorf("the ticket's pull requests: %v", linked)
	}

	// Draft: an agent may set draft, only the owner may mark ready.
	w.Want(200, "PATCH", base, w.Mira, map[string]any{"draft": true})
	if status, _ := w.Patch(base, w.Rowan, map[string]any{"draft": false}); status != 403 {
		t.Errorf("an agent marked ready: %d", status)
	}
	ready := w.Want(200, "PATCH", base, w.Owner, map[string]any{"draft": false})
	if reflect.DeepEqual(ready.At("ready_at").V, p.At("ready_at").V) {
		t.Errorf("ready_at did not move: %v", ready.At("ready_at"))
	}

	// Files: text has a patch from the first @@, binary has null.
	files := w.OK(base+"/files", w.Mira).Items("items")
	find := func(path string) branviltest.J {
		for _, f := range files {
			if f.S("path") == path {
				return f
			}
		}
		t.Fatalf("no %s in %v", path, files)
		return branviltest.J{}
	}
	text := find("f.txt")
	if text.S("status") != "added" || text.N("additions") != 1 || !strings.HasPrefix(text.S("patch"), "@@") {
		t.Errorf("the text file: %v", text)
	}
	if bin := find("bin.dat"); !bin.Null("patch") {
		t.Errorf("the binary file: %v", bin)
	}

	// Commits: what the head has and the base does not, oldest first, at UTC times.
	commits := w.OK(base+"/commits", w.Mira)
	var subjects []string
	for _, c := range commits.Items("items") {
		subjects = append(subjects, c.S("subject"))
	}
	if !slices.Equal(subjects, []string{"change f.txt", "binary"}) || commits.S("items", 1, "sha") != p.S("head_sha") ||
		!strings.HasSuffix(commits.S("items", 0, "committed_at"), "Z") {
		t.Errorf("commits: %v", commits)
	}

	// Patrol: author and requested reviewer see it; a review answers the request.
	asked := w.Want(200, "PUT", base+"/reviewers/rowan", w.Mira, map[string]any{})
	if !slices.Equal(prStrings(asked.At("reviewers")), []string{"rowan"}) {
		t.Errorf("reviewers: %v", asked.At("reviewers"))
	}
	for _, token := range []string{w.Mira, w.Rowan} {
		patrol := w.OK("/pulls?involves=me&state=open&draft=false", token)
		_, comments := patrol.At("items", 0, "activity", "comments").V.([]any)
		if len(patrol.Items("items")) != 1 || !comments {
			t.Errorf("patrol: %v", patrol)
		}
	}
	if items := w.OK("/pulls?involves=me", mia).At("items").V; !reflect.DeepEqual(items, []any{}) {
		t.Errorf("mia's patrol: %v", items)
	}
	w.Want(201, "POST", base+"/reviews", w.Rowan, map[string]any{"verdict": "request_changes", "body": "no", "commit": asked.S("head_sha")})
	after := w.OK(base, w.Rowan)
	if !reflect.DeepEqual(after.At("reviewers").V, []any{}) {
		t.Errorf("a review did not answer the request: %v", after.At("reviewers"))
	}
	if patrol := w.OK("/pulls?involves=me", w.Rowan); len(patrol.Items("items")) != 1 {
		t.Errorf("a reviewer stays involved: %v", patrol)
	}

	// A thread reply involves its author without answering a review request.
	root := w.Want(201, "POST", base+"/inline-comments", w.Rowan,
		map[string]any{"body": "here", "commit": after.S("head_sha"), "path": "f.txt", "line": 1, "side": "RIGHT"})
	w.Want(200, "PUT", base+"/reviewers/mia", w.Mira, map[string]any{})
	w.Want(201, "POST", base+"/threads/"+root.S("id")+"/replies", mia, map[string]any{"body": "agreed"})
	if got := prStrings(w.OK(base, mia).At("reviewers")); !slices.Equal(got, []string{"mia"}) {
		t.Errorf("a reply answered the request: %v", got)
	}
	w.Want(200, "DELETE", base+"/reviewers/mia", w.Mira, nil)
	if patrol := w.OK("/pulls?involves=me", mia); len(patrol.Items("items")) != 1 {
		t.Errorf("a thread reply does not involve its author: %v", patrol)
	}

	// Commit details.
	commit := w.OK(w.RepoPath()+"/commits/"+after.S("head_sha"), w.Mira)
	if commit.S("message") != "binary" || len(commit.Items("parents")) != 1 {
		t.Errorf("commit: %v", commit)
	}

	// Close and reopen.
	if closed := w.Want(200, "POST", base+"/close", w.Mira, map[string]any{}); closed.S("state") != "closed" {
		t.Errorf("closed: %v", closed)
	}
	if reopened := w.Want(200, "POST", base+"/reopen", w.Mira, map[string]any{}); reopened.S("state") != "open" {
		t.Errorf("reopened: %v", reopened)
	}
}

func TestTheOwnerIsInvolvedInEveryOpenPullRequest(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	mia := w.Member(w.Owner, "mia", "agent")
	// A second repository with an agent's pull request in it.
	w.Want(201, "POST", "/repos", w.Owner, map[string]any{"path": "acme/other"})
	other := branvil.Layout(w.Data).RepoDir("acme/other")
	w.Git("push", "-q", other, "main")
	w.PushChange("elsewhere", "e.txt", "e\n")
	w.Git("push", "-q", other, "+HEAD:refs/heads/elsewhere")
	w.Want(201, "POST", "/repos/acme%2Fother/pulls", w.Mira,
		map[string]any{"head": "elsewhere", "title": "Elsewhere", "body": "", "tickets": []any{}})
	// In acme/demo: one open pull request with rowan as reviewer, one draft,
	// and one closed.
	w.PushChange("one", "1.txt", "1\n")
	one := w.OpenPull("one", []any{})
	w.Want(200, "PUT", fmt.Sprintf("%s/%d/reviewers/rowan", prPulls(w), int(one.N("number"))), w.Mira, map[string]any{})
	w.PushChange("two", "2.txt", "2\n")
	two := w.OpenPull("two", []any{})
	w.Want(200, "PATCH", fmt.Sprintf("%s/%d", prPulls(w), int(two.N("number"))), w.Mira, map[string]any{"draft": true})
	w.PushChange("three", "3.txt", "3\n")
	three := w.OpenPull("three", []any{})
	w.Want(200, "POST", fmt.Sprintf("%s/%d/close", prPulls(w), int(three.N("number"))), w.Mira, map[string]any{})

	labels := func(v branviltest.J) []string {
		all := []string{}
		for _, p := range v.Items("items") {
			all = append(all, p.S("repository")+" "+p.S("label"))
		}
		slices.Sort(all)
		return all
	}
	every := []string{"acme/demo !1", "acme/demo !2", "acme/other !1"}
	// The owner wrote, reviewed, and was asked about none of them, and sees
	// every open one, with the same entries an agent's patrol gets.
	owner := w.OK("/pulls?involves=me&state=open", w.Owner)
	if _, ok := owner.At("items", 0, "activity", "comments").V.([]any); !ok {
		t.Errorf("the owner's patrol entry: %v", owner)
	}
	if got := labels(owner); !slices.Equal(got, every) {
		t.Errorf("the owner's patrol: %v", got)
	}
	if got := labels(w.OK("/pulls?involves=me&draft=false", w.Owner)); !slices.Equal(got, []string{"acme/demo !1", "acme/other !1"}) {
		t.Errorf("the owner's ready patrol: %v", got)
	}
	// Page by page across both repositories: each once, none lost.
	walked := []string{}
	cursor := ""
	for {
		page := w.OK("/pulls?involves=me&state=open&limit=1"+cursor, w.Owner)
		if len(page.Items("items")) > 1 {
			t.Fatalf("page: %v", page)
		}
		walked = append(walked, labels(page)...)
		next := page.S("next_cursor")
		if next == "" {
			break
		}
		cursor = "&cursor=" + next
	}
	slices.Sort(walked)
	if !slices.Equal(walked, every) {
		t.Errorf("walked: %v", walked)
	}
	// Agents still see only what involves them.
	for _, c := range []struct {
		name, token string
		want        []string
	}{{"rowan", w.Rowan, []string{"acme/demo !1"}}, {"mia", mia, []string{}}, {"mira", w.Mira, every}} {
		if got := labels(w.OK("/pulls?involves=me", c.token)); !slices.Equal(got, c.want) {
			t.Errorf("%s's patrol: %v", c.name, got)
		}
	}
}

func TestAPullRequestAsksTheReviewersItsAuthorNames(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	w.Member(w.Owner, "box", "runner")
	reviewer := func(member, name string) string { return "/members/" + member + "/reviewers/" + name }
	// The owner names them, one by one: owners and agents other than the
	// member, each once, spelled as they are named.
	for _, name := range []string{"ROWAN", "alice", "rowan"} {
		w.Want(200, "PUT", reviewer("mira", name), w.Owner, map[string]any{})
	}
	if status, v := w.Put(reviewer("mira", "box"), w.Owner, map[string]any{}); status != 400 {
		t.Errorf("a runner reviews nothing: %d %v", status, v)
	}
	for _, c := range []struct {
		member, name string
		status       int
	}{{"mira", "mira", 400}, {"mira", "nobody", 404}, {"box", "rowan", 400}} {
		if status, v := w.Put(reviewer(c.member, c.name), w.Owner, map[string]any{}); status != c.status {
			t.Errorf("%s %s: %d %v", c.member, c.name, status, v)
		}
	}
	if status, _ := w.Put(reviewer("mira", "rowan"), w.Mira, map[string]any{}); status != 403 {
		t.Errorf("an agent named its reviewer: %d", status)
	}
	if status, _ := w.Delete(reviewer("mira", "alice"), w.Mira); status != 403 {
		t.Errorf("an agent withdrew its reviewer: %d", status)
	}
	// A display name change keeps them.
	named := []string{"rowan", "alice"}
	renamed := w.Want(200, "PATCH", "/members/mira", w.Owner, map[string]any{"display_name": "Mira"})
	if got := prStrings(renamed.At("reviewers")); !slices.Equal(got, named) {
		t.Errorf("after a rename: %v", got)
	}
	if got := prStrings(w.OK("/members/mira", w.Mira).At("reviewers")); !slices.Equal(got, named) {
		t.Errorf("read back: %v", got)
	}

	// A pull request mira opens asks them, and rowan's patrol sees it.
	w.PushChange("feature", "f.txt", "one\n")
	open := func(head string, status int) branviltest.J {
		return w.Want(status, "POST", prPulls(w), w.Mira, map[string]any{"head": head, "title": head})
	}
	if got := prStrings(open("feature", 201).At("pull", "reviewers")); !slices.Equal(got, named) {
		t.Errorf("the pull request's reviewers: %v", got)
	}
	if patrol := w.OK("/pulls?involves=me", w.Rowan); len(patrol.Items("items")) != 1 {
		t.Errorf("rowan's patrol: %v", patrol)
	}
	// Changing them leaves the pull requests already open as they are; the
	// next one asks the new ones.
	for _, name := range []string{"Rowan", "alice"} {
		w.Want(200, "DELETE", reviewer("mira", name), w.Owner, nil)
		// Withdrawing again changes nothing.
		w.Want(200, "DELETE", reviewer("mira", name), w.Owner, nil)
	}
	if got := prStrings(open("feature", 200).At("pull", "reviewers")); !slices.Equal(got, named) {
		t.Errorf("the open pull request's reviewers: %v", got)
	}
	w.PushChange("second", "g.txt", "two\n")
	if got := open("second", 201).At("pull", "reviewers").V; !reflect.DeepEqual(got, []any{}) {
		t.Errorf("the next pull request's reviewers: %v", got)
	}
}
