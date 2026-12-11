package branvil_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/branvil/store"
)

func TestRepositoryPagesPutRecentUpdatesFirstAndVisitEveryMatchingPull(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	head := w.PushChange("feature", "f.txt", "one")
	pulls := prPulls(w)
	var closed []branviltest.J
	for range 32 {
		p := w.OpenPull("feature", []any{})
		closed = append(closed, w.Want(200, "POST", fmt.Sprintf("%s/%d/close", pulls, int(p.N("number"))), w.Mira, map[string]any{}))
	}
	// Merging is #634's: the last pull request is merged in its record, as a
	// fast-forward merge leaves it; its close stands in for the merge's
	// update (one revision, its time).
	base := w.Git("rev-parse", "main")
	w.Stop()
	db := branvil.Layout(w.Data).DB()
	branviltest.EditRecords(t, db, store.Pulls, func(p map[string]any) {
		if p["number"] == json.Number("32") {
			p["merged"], p["merged_at"], p["closed_at"] = true, p["updated_at"], p["updated_at"]
			p["merge_sha"], p["merged_head"], p["merged_base"] = head, head, base
		}
	})
	if err := branvil.Reindex(w.Data, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	w.Restart()

	w.PushChange("feature", "f.txt", "two")
	open := w.OpenPull("feature", []any{})
	// An older PR updated recently belongs ahead of recently created PRs.
	closed[0] = w.Want(200, "PATCH", pulls+"/1", w.Mira, map[string]any{"title": "Recently updated"})
	for _, state := range []string{"closed", "all", "open"} {
		var expected []branviltest.J
		if state != "open" {
			expected = slices.Clone(closed)
		}
		if state != "closed" {
			expected = append(expected, open)
		}
		slices.SortFunc(expected, func(a, b branviltest.J) int {
			return cmp.Or(strings.Compare(b.S("updated_at"), a.S("updated_at")), cmp.Compare(b.N("number"), a.N("number")))
		})
		var walked []float64
		cursor := ""
		for {
			page := w.OK(fmt.Sprintf("%s?state=%s&head=feature&base=main%s", pulls, state, cursor), w.Mira)
			rows := page.Items("items")
			if walked == nil && state != "open" {
				if len(rows) != 30 || rows[0].N("number") != 1 {
					t.Errorf("%s: the first page has %d rows from %v", state, len(rows), rows[0].At("number"))
				}
				if !slices.ContainsFunc(rows, func(p branviltest.J) bool { return p.N("number") == 32 && p.B("merged") }) {
					t.Errorf("%s: the first page lacks the merged !32", state)
				}
			}
			for _, p := range rows {
				walked = append(walked, p.N("number"))
			}
			if page.Null("next_cursor") {
				break
			}
			next := page.S("next_cursor")
			// Cursors cannot silently change their state or branch filters.
			for _, condition := range []string{"state=all&head=other&base=main", "state=closed&head=feature&base=other"} {
				if status, v := w.Get(fmt.Sprintf("%s?%s&cursor=%s", pulls, condition, next), w.Mira); status != 400 {
					t.Errorf("%s with the cursor of %s: %d %v", condition, state, status, v)
				}
			}
			cursor = "&cursor=" + next
		}
		var want []float64
		for _, p := range expected {
			want = append(want, p.N("number"))
		}
		if !reflect.DeepEqual(walked, want) {
			t.Errorf("%s: walked %v, not %v", state, walked, want)
		}
	}
	empty := w.OK(pulls+"?state=all&head=missing", w.Mira)
	if !reflect.DeepEqual(empty.At("items").V, []any{}) || !empty.Null("next_cursor") {
		t.Errorf("no match: %v", empty)
	}
}

// needApprovals sets the approvals a merge in the world's repository needs.
func needApprovals(w *branviltest.World, n int) {
	w.T.Helper()
	repo := w.OK(w.RepoPath(), w.Owner)
	v := w.Want(200, "PATCH", w.RepoPath(), w.Owner, map[string]any{"revision": repo.At("revision").V, "required_approvals": n})
	if v.N("required_approvals") != float64(n) {
		w.T.Errorf("required_approvals %d: %v", n, v)
	}
}

// reviewerStates are the review states of the pull request pull, as
// [member, requested, verdict, outdated], and its approvals.
func reviewerStates(w *branviltest.World, pull string) ([]any, float64) {
	w.T.Helper()
	p := w.OK(pull, w.Mira)
	var states []any
	for _, x := range p.Items("review_states") {
		states = append(states, []any{x.At("member").V, x.At("requested").V, x.At("verdict").V, x.At("outdated").V})
	}
	return states, p.N("approvals")
}

// wantReviewerStates requires the review states and approvals of pull.
func wantReviewerStates(w *branviltest.World, pull string, states []any, approvals float64) {
	w.T.Helper()
	if got, n := reviewerStates(w, pull); !reflect.DeepEqual(got, states) || n != approvals {
		w.T.Errorf("review states %v with %v approvals, not %v with %v", got, n, states, approvals)
	}
}

// submitReview submits a review of commit on the base pull shows now and
// returns its status, 201 or 400.
func submitReview(w *branviltest.World, pull, token, verdict, commit string) int {
	w.T.Helper()
	base := w.OK(pull, token).At("base_sha").V
	status, v := w.Post(pull+"/reviews", token, map[string]any{"verdict": verdict, "commit": commit, "base": base})
	if status != 201 && status != 400 {
		w.T.Errorf("%s: %d %v", verdict, status, v)
	}
	return status
}

func TestReviewerStatesDecideTheApprovals(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	// A new repository needs one approval; a count is never negative.
	if v := w.Want(201, "POST", "/repos", w.Owner, map[string]any{"path": "acme/other"}); v.N("required_approvals") != 1 {
		t.Errorf("a new repository: %v", v)
	}
	repo := w.OK(w.RepoPath(), w.Owner)
	if status, v := w.Patch(w.RepoPath(), w.Owner, map[string]any{"revision": repo.At("revision").V, "required_approvals": -1}); status < 400 || status >= 500 {
		t.Errorf("a negative count: %d %v", status, v)
	}
	needApprovals(w, 2)

	head := w.PushChange("feature", "f.txt", "one\n")
	pull := fmt.Sprintf("%s/%d", prPulls(w), int(w.OpenPull("feature", []any{}).N("number")))
	for _, name := range []string{"rowan", "alice"} {
		w.Want(200, "PUT", pull+"/reviewers/"+name, w.Owner, map[string]any{})
	}
	wantReviewerStates(w, pull, []any{[]any{"rowan", true, nil, false}, []any{"alice", true, nil, false}}, 0)

	// The author only comments, and is no reviewer.
	for _, c := range []struct {
		verdict string
		status  int
	}{{"approve", 400}, {"request_changes", 400}, {"comment", 201}} {
		if got := submitReview(w, pull, w.Mira, c.verdict, head); got != c.status {
			t.Errorf("the author's %s: %d, not %d", c.verdict, got, c.status)
		}
	}
	// The last approve or request_changes decides; a comment keeps it, and
	// stands only for those who only commented.
	review := func(token, verdict, commit string) {
		t.Helper()
		if got := submitReview(w, pull, token, verdict, commit); got != 201 {
			t.Errorf("%s on %s: %d", verdict, commit, got)
		}
	}
	review(w.Rowan, "request_changes", head)
	review(w.Rowan, "comment", head)
	if states, _ := reviewerStates(w, pull); !reflect.DeepEqual(states[0], []any{"rowan", false, "request_changes", false}) {
		t.Errorf("after request_changes and a comment: %v", states)
	}
	review(w.Rowan, "approve", head)
	review(w.Rowan, "comment", head)
	review(w.Owner, "comment", head)
	wantReviewerStates(w, pull, []any{[]any{"rowan", false, "approve", false}, []any{"alice", false, "comment", false}}, 1)
	// A reply in a thread is no review.
	thread := w.Want(201, "POST", pull+"/inline-comments", w.Mira,
		map[string]any{"body": "why?", "commit": head, "path": "f.txt", "line": 1, "side": "RIGHT"})
	reply := w.Want(201, "POST", pull+"/threads/"+thread.S("id")+"/replies", w.Owner, map[string]any{"body": "because"})
	if _, n := reviewerStates(w, pull); n != 1 {
		t.Errorf("after a thread reply: %v approvals", n)
	}
	// The author answers the reply. (Rust then merges, refused with 1 of 2
	// approvals: merging is #634's.)
	w.Want(200, "POST", pull+"/reactions", w.Mira, map[string]any{"target_id": reply.At("id").V, "reaction": "ack"})
	review(w.Owner, "approve", head)
	if _, n := reviewerStates(w, pull); n != 2 {
		t.Errorf("after the owner's approval: %v approvals", n)
	}

	// A new head leaves the approvals on the old one; a new request asks again.
	head2 := w.PushChange("feature", "f.txt", "one\ntwo\n")
	w.Want(200, "PUT", pull+"/reviewers/rowan", w.Owner, map[string]any{})
	outdated := []any{[]any{"rowan", true, "approve", true}, []any{"alice", false, "approve", true}}
	wantReviewerStates(w, pull, outdated, 0)
	// A comment on the new head keeps the approval on the old one.
	review(w.Owner, "comment", head2)
	wantReviewerStates(w, pull, outdated, 0)
	for _, token := range []string{w.Rowan, w.Owner} {
		review(token, "approve", head2)
	}
	if _, n := reviewerStates(w, pull); n != 2 {
		t.Errorf("after approvals of the new head: %v approvals", n)
	}

	// 0 asks for none. (Rust merges a second pull request refused with 1
	// and accepted with 0: merging is #634's.)
	needApprovals(w, 1)
	needApprovals(w, 0)
}
