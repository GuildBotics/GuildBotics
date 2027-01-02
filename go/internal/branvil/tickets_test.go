package branvil_test

import (
	"bytes"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
)

// cardRefs are the cards of a list named `<repository>#<key>`.
func cardRefs(list branviltest.J) []string {
	refs := []string{}
	for _, card := range list.Items("items") {
		refs = append(refs, card.S("repository")+"#"+card.S("key"))
	}
	return refs
}

// escapeQuery percent-encodes what a client encodes in a query: bytes
// beyond ASCII and the double quote.
func escapeQuery(query string) string {
	var out strings.Builder
	for _, b := range []byte(query) {
		if b >= 0x80 || b == '"' {
			fmt.Fprintf(&out, "%%%02X", b)
		} else {
			out.WriteByte(b)
		}
	}
	return out.String()
}

func same(a, b branviltest.J) bool { return reflect.DeepEqual(a.V, b.V) }

func TestTextSearchCombinesWordsFiltersAndPagination(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	for _, c := range []struct{ title, body, label, assignee, lane string }{
		{"unrelated", "", "bug", "mira", "ready"},
		{"検索 Alpha ÄPFEL", "本文 BETA ÜBER", "bug", "mira", "ready"},
		{"検索 alpha", "本文 beta", "docs", "mira", "ready"},
		{"検索 alpha", "本文 beta", "bug", "rowan", "ready"},
		{"検索 alpha", "本文 beta", "bug", "mira", "new"},
		{"検索 ALPHA", "本文 beta", "bug", "mira", "ready"},
		{"検索 alpha", "本文 beta", "bug", "mira", "ready"},
		{"検索 alpha", "本文 only", "bug", "mira", "ready"},
	} {
		w.Want(201, "POST", ticketsPath(w), w.Mira, map[string]any{
			"title": c.title, "body": c.body, "labels": []string{c.label},
			"assignee": c.assignee, "lane": c.lane,
		})
	}
	w.Want(200, "PATCH", ticketsPath(w)+"/7", w.Mira, map[string]any{"state": "closed", "state_reason": "completed"})
	for _, c := range []struct {
		query string
		want  []string
	}{
		{"q=検索%20bEtA&state=all", []string{"2", "3", "4", "5", "6", "7"}},
		{"q=検索%20bEtA", []string{"2", "3", "4", "5", "6"}},
		{"q=検索%20bEtA&state=closed", []string{"7"}},
		{"q=ALPHA%20BETA&label=docs", []string{"3"}},
		{"q=äpfel%20über", []string{"2"}},
		{"q=missing", nil},
		{"q=\"", nil},
		{"q=", []string{"1", "2", "3", "4", "5", "6", "8"}},
		{"q=%20%09%E3%80%80", []string{"1", "2", "3", "4", "5", "6", "8"}},
	} {
		if got := keysOf(w.OK(ticketsPath(w)+"?"+escapeQuery(c.query), w.Mira).At("items")); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, not %v", c.query, got, c.want)
		}
	}
	// Both the primary scan and label-index scan must filter before paging.
	for _, label := range []string{"", "&label=bug"} {
		query := escapeQuery("q=検索%20ALPHA%20本文%20beta&lane=ready&assignee=me" + label + "&limit=1")
		first := w.OK(ticketsPath(w)+"?"+query, w.Mira)
		if first.S("items", 0, "key") != "2" {
			t.Errorf("%s: first page %v", label, first)
		}
		cursor := first.S("next_cursor")
		second := w.OK(ticketsPath(w)+"?"+query+"&cursor="+cursor, w.Mira)
		want := "3"
		if label != "" {
			want = "6"
		}
		if second.S("items", 0, "key") != want {
			t.Errorf("%s: second page %v, not %s", label, second, want)
		}
		changed := strings.ReplaceAll(query, "beta", "only")
		status, answer := w.Get(ticketsPath(w)+"?"+changed+"&cursor="+cursor, w.Mira)
		branviltest.WantError(t, status, answer, 400, "invalid_cursor", "a cursor of another query")
	}
}

func TestCreationCommitsAssignmentModeRelationsAndLaneTogether(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	parent := w.Ticket("Parent")
	blocker := w.Ticket("Blocker")
	// Ready already, so that only the created ticket takes the lane's start.
	for _, t := range []branviltest.J{parent, blocker} {
		w.Want(200, "PUT", pathOf(w, t)+"/board", w.Mira, map[string]any{"lane": "ready"})
	}
	for _, interactive := range []bool{false, true} {
		for _, relation := range []string{"none", "parent", "blocker", "both"} {
			withParent := relation == "parent" || relation == "both"
			withBlocker := relation == "blocker" || relation == "both"
			input := map[string]any{"title": "Created complete", "interactive": interactive, "assignee": "mira"}
			if withParent {
				input["parent"] = parent.S("url")
			}
			if withBlocker {
				input["blocked_by"] = []string{blocker.S("url"), blocker.S("url")}
			}
			ticket := w.Want(201, "POST", ticketsPath(w), w.Mira, input)
			what := fmt.Sprint(interactive, " ", relation)
			lane := "ready"
			if relation == "none" {
				lane = "new"
			}
			if first := w.OK("/workspaces/acme/board/cards?lane="+lane, w.Mira).S("items", 0, "key"); first != ticket.S("key") {
				t.Errorf("%s: first in %s: %s, want %s", what, lane, first, ticket.S("key"))
			}
			if ticket.S("lane") != lane || ticket.B("interactive") != interactive ||
				ticket.S("assignee", "name") != "mira" ||
				!same(ticket.At("assignee", "assigned_at"), ticket.At("created_at")) ||
				ticket.Null("parent") == withParent {
				t.Errorf("%s: %v", what, ticket)
			}
			if want := map[bool]int{false: 0, true: 1}[withBlocker]; len(ticket.Items("blocked_by")) != want {
				t.Errorf("%s: blocked by %v", what, ticket.At("blocked_by"))
			}
			if _, got := w.Get(ticketsPath(w)+"/"+ticket.S("key"), w.Mira); !reflect.DeepEqual(got, ticket.V) {
				t.Errorf("%s: read %v, created %v", what, got, ticket)
			}
			// The references' indexes were written in the same transaction.
			if withParent && !slices.ContainsFunc(w.OK(ticketsPath(w)+"/1", w.Mira).Items("children"),
				func(c branviltest.J) bool { return c.S("url") == ticket.S("url") }) {
				t.Errorf("%s: not a child of its parent", what)
			}
		}
	}
	for _, lane := range []string{"new", "ready", "in_progress"} {
		ticket := w.Want(201, "POST", ticketsPath(w), w.Mira,
			map[string]any{"title": "Explicit", "lane": lane, "interactive": true, "assignee": "alice"})
		if ticket.S("lane") != lane || ticket.S("assignee", "name") != "alice" {
			t.Errorf("%s: %v", lane, ticket)
		}
	}
}

func TestCreationRejectsInvalidInitialStateWithoutLeavingATicket(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	parent := w.Ticket("Parent")
	status, answer := w.Post(ticketsPath(w), w.Owner, map[string]any{"title": "Invalid", "lane": "done"})
	branviltest.WantError(t, status, answer, 400, "invalid", "a ticket created done")
	status, answer = w.Post(ticketsPath(w), w.Mira, map[string]any{"title": " "})
	branviltest.WantError(t, status, answer, 400, "invalid", "blank ticket title")
	for _, input := range []map[string]any{
		{"assignee": "missing"},
		{"parent": "https://elsewhere/tickets/1"},
		{"blocked_by": []string{"https://elsewhere/tickets/1"}},
		{"lane": "in_progress", "blocked_by": []string{parent.S("url")}},
		{"parent": parent.S("url"), "blocked_by": []string{parent.S("url")}},
	} {
		input["title"] = "Invalid"
		if status, answer := w.Post(ticketsPath(w), w.Mira, input); status != 400 && status != 404 && status != 409 {
			t.Errorf("%v: %d %v", input, status, answer)
		}
		if status, _ := w.Get(ticketsPath(w)+"/2", w.Mira); status != 404 {
			t.Errorf("%v left a ticket: %d", input, status)
		}
	}
	if key := w.Ticket("Next").S("key"); key != "2" {
		t.Errorf("the next ticket is #%s", key)
	}
}

func TestDeletingATicketRemovesItsSourcesAndIndexesButKeepsNumbers(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	parent := w.Ticket("Parent")
	blocker := w.Ticket("Blocker")
	w.Ticket("To delete")
	path := ticketsPath(w) + "/3"
	// The same attachment and mention have other sources that must survive.
	req, err := http.NewRequest("POST", w.URL+branvil.APIPrefix+w.RepoPath()+"/attachments",
		bytes.NewReader([]byte("\x89PNG\r\n\x1a\nrest")))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+w.Mira)
	req.Header.Set("Content-Type", "image/png")
	status, image := w.Do(req)
	if status != 201 {
		t.Fatalf("upload: %d %v", status, image)
	}
	body := fmt.Sprintf("@mira ![image](%s)", branviltest.J{V: image}.S("url"))
	w.Want(200, "PATCH", path, w.Owner, map[string]any{
		"body": body, "add_labels": []string{"bug", "docs"}, "parent": parent.S("url"),
		"add_blocked_by": []string{blocker.S("url")}, "state": "closed", "state_reason": "not_planned",
	})
	comment := w.Want(201, "POST", path+"/comments", w.Mira, map[string]any{"body": body})
	w.Want(200, "POST", path+"/reactions", w.Rowan, map[string]any{"target_id": comment.S("id"), "reaction": "ack"})
	kept := w.Want(201, "POST", ticketsPath(w)+"/1/comments", w.Mira, map[string]any{"body": body})
	events := w.Events(w.Owner)
	w.Want(204, "DELETE", path, w.Owner, nil)
	var expected []map[string]any
	for _, id := range []string{"1", "2", "3"} {
		expected = append(expected, map[string]any{"kind": "ticket", "path": branviltest.Repo, "id": id, "actor": "owner"})
	}
	expected = append(expected, map[string]any{"kind": "board", "path": branviltest.WS, "actor": "owner"})
	events.Expect(expected...)
	events.Close()
	for _, suffix := range []string{"", "/comments", "/pulls", "/attachments"} {
		if status, _ := w.Get(path+suffix, w.Mira); status != 404 {
			t.Errorf("GET %s of the deleted ticket: %d", suffix, status)
		}
	}
	if status, _ := w.Delete(path, w.Owner); status != 404 {
		t.Errorf("deleting again: %d", status)
	}
	if status, _ := w.Post(ticketsPath(w)+"/1/reactions", w.Owner,
		map[string]any{"target_id": comment.S("id"), "reaction": "ack"}); status != 404 {
		t.Errorf("reacting to a deleted comment: %d", status)
	}
	if children := w.OK(ticketsPath(w)+"/1", w.Mira).Items("children"); len(children) != 0 {
		t.Errorf("children: %v", children)
	}
	if blocks := w.OK(ticketsPath(w)+"/2", w.Mira).Items("blocks"); len(blocks) != 0 {
		t.Errorf("blocks: %v", blocks)
	}
	for _, list := range []string{ticketsPath(w) + "?state=all&label=bug", "/workspaces/acme/board/closed"} {
		if items := w.OK(list, w.Mira).At("items"); !reflect.DeepEqual(items.V, []any{}) {
			t.Errorf("%s: %v", list, items)
		}
	}
	if got := keysOf(w.OK("/workspaces/acme/tickets?mentions=me", w.Mira).At("items")); !slices.Equal(got, []string{"1"}) {
		t.Errorf("mentions: %v", got)
	}
	attachments := w.OK(ticketsPath(w)+"/1/attachments", w.Mira)
	if got := attachments.At("items", 0, "referenced_by"); !reflect.DeepEqual(got.V, []any{kept.S("id")}) {
		t.Errorf("the attachment is referenced by %v", got)
	}
	if cards := w.OK("/workspaces/acme/board/cards?state=all", w.Mira).Items("items"); len(cards) != 2 {
		t.Errorf("cards: %v", cards)
	}
	if key := w.Ticket("Next").S("key"); key != "4" {
		t.Errorf("the next ticket is #%s", key)
	}
	// Open tickets are deletable as well.
	w.Want(204, "DELETE", ticketsPath(w)+"/4", w.Owner, nil)
	if key := w.Ticket("Next again").S("key"); key != "5" {
		t.Errorf("the next ticket is #%s", key)
	}
	checkIndexesOffline(t, w)
}

func TestTicketDeletionRequiresOwnerAndRefusesIncomingReferences(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	one := w.Ticket("Target")
	two := w.Ticket("Referrer")
	path := ticketsPath(w) + "/1"
	other := ticketsPath(w) + "/2"
	comment := w.Want(201, "POST", path+"/comments", w.Mira, map[string]any{"body": "@rowan keep me"})
	runner := w.Member(w.Owner, "delete-runner", "runner")
	before := w.OK(path, w.Owner)
	for _, c := range []struct {
		token  string
		status int
	}{{w.Mira, 403}, {w.Rowan, 403}, {runner, 403}, {"invalid", 401}} {
		if status, _ := w.Delete(path, c.token); status != c.status {
			t.Errorf("deleting as %s: %d, not %d", c.token, status, c.status)
		}
		if got := w.OK(path, w.Owner); !same(got, before) {
			t.Errorf("a refused deletion changed the ticket: %v", got)
		}
	}
	for _, c := range []struct {
		patch map[string]any
		code  string
		clear map[string]any
	}{
		{map[string]any{"parent": one.S("url")}, "delete_has_children", map[string]any{"parent": nil}},
		{map[string]any{"add_blocked_by": []string{one.S("url")}}, "delete_blocks_tickets",
			map[string]any{"remove_blocked_by": []string{one.S("url")}}},
	} {
		w.Want(200, "PATCH", other, w.Owner, c.patch)
		// Closed referrers still protect their target.
		for _, state := range []string{"open", "closed"} {
			w.Want(200, "PATCH", other, w.Owner, map[string]any{"state": state})
			before := w.OK(path, w.Owner)
			referring := w.OK(other, w.Owner)
			status, refusal := w.Delete(path, w.Owner)
			branviltest.WantError(t, status, refusal, 409, c.code, c.code+" "+state)
			if got := w.OK(path, w.Owner); !same(got, before) {
				t.Errorf("%s %s: the target changed: %v", c.code, state, got)
			}
			if got := w.OK(other, w.Owner); !same(got, referring) {
				t.Errorf("%s %s: the referrer changed: %v", c.code, state, got)
			}
			if got := w.OK(path+"/comments", w.Owner).At("items"); !reflect.DeepEqual(got.V, []any{comment.V}) {
				t.Errorf("%s %s: comments %v", c.code, state, got)
			}
		}
		w.Want(200, "PATCH", other, w.Owner, c.clear)
	}
	w.PushChange("delete-linked", "change.txt", "change\n")
	pull := w.OpenPull("delete-linked", []any{map[string]any{"url": one.S("url"), "closes": false}})
	pullPath := fmt.Sprintf("%s/pulls/%d", w.RepoPath(), int(pull.N("number")))
	for _, closed := range []bool{false, true} {
		if closed {
			w.Want(200, "POST", pullPath+"/close", w.Owner, map[string]any{})
		}
		before := w.OK(path, w.Owner)
		status, refusal := w.Delete(path, w.Owner)
		branviltest.WantError(t, status, refusal, 409, "delete_linked_pull", fmt.Sprint("linked to a pull request, closed ", closed))
		if got := w.OK(path, w.Owner); !same(got, before) {
			t.Errorf("closed %v: the target changed: %v", closed, got)
		}
	}
	w.Want(200, "PATCH", pullPath, w.Owner, map[string]any{"tickets": []any{}})
	w.Want(204, "DELETE", path, w.Owner, nil)
	if got := w.OK(other, w.Owner).S("url"); got != two.S("url") {
		t.Errorf("the referrer: %s", got)
	}
	checkIndexesOffline(t, w)
}

func TestCommentEditAndDeletePreserveIdentityAndEnforcePermissions(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	w.Ticket("Comment changes")
	w.Ticket("Another ticket")
	one := ticketsPath(w) + "/1"
	two := ticketsPath(w) + "/2"
	original := w.Want(201, "POST", one+"/comments", w.Mira,
		map[string]any{"body": "Original", "meta": map[string]any{"routing": "suppress", "kind": "test"}})
	id := original.S("id")
	path := one + "/comments/" + id
	next := w.Want(201, "POST", one+"/comments", w.Rowan, map[string]any{"body": "Next"})
	w.Post(one+"/reactions", w.Rowan, map[string]any{"target_id": id, "reaction": "ack"})
	runner := w.Member(w.Owner, "comment-runner", "runner")
	for _, c := range []struct {
		token  string
		status int
	}{{w.Rowan, 403}, {runner, 403}, {"invalid", 401}} {
		if status, _ := w.Patch(path, c.token, map[string]any{"body": "Forbidden"}); status != c.status {
			t.Errorf("editing as %s: %d, not %d", c.token, status, c.status)
		}
		if status, _ := w.Delete(path, c.token); status != c.status {
			t.Errorf("deleting as %s: %d, not %d", c.token, status, c.status)
		}
	}
	for _, bad := range []string{two + "/comments/" + id, one + "/comments/missing"} {
		if status, _ := w.Patch(bad, w.Owner, map[string]any{"body": "Wrong target"}); status != 404 {
			t.Errorf("editing %s: %d", bad, status)
		}
		if status, _ := w.Delete(bad, w.Owner); status != 404 {
			t.Errorf("deleting %s: %d", bad, status)
		}
	}
	for _, body := range []map[string]any{{"body": "  "}, {"body": ""}, {"body": "ok", "meta": map[string]any{}}, {}} {
		if status, _ := w.Patch(path, w.Mira, body); status != 400 {
			t.Errorf("editing with %v: %d", body, status)
		}
	}
	for _, c := range []struct{ token, body string }{{w.Mira, "By author"}, {w.Owner, "By owner"}} {
		edited := w.Want(200, "PATCH", path, c.token, map[string]any{"body": c.body})
		if edited.S("body") != c.body {
			t.Errorf("edited: %v", edited)
		}
		for _, field := range []string{"id", "url", "author", "created_at", "meta"} {
			if !same(edited.At(field), original.At(field)) {
				t.Errorf("%s changed: %v, was %v", field, edited.At(field), original.At(field))
			}
		}
		if want := []any{map[string]any{"author": "rowan", "reaction": "ack"}}; !reflect.DeepEqual(edited.At("reactions").V, want) {
			t.Errorf("reactions: %v", edited.At("reactions"))
		}
		if got := w.OK(one+"/comments", w.Mira).At("items"); !reflect.DeepEqual(got.V, []any{edited.V, next.V}) {
			t.Errorf("comments: %v", got)
		}
		cards := w.OK("/workspaces/acme/board/cards", w.Mira).Items("items")
		i := slices.IndexFunc(cards, func(card branviltest.J) bool { return card.S("key") == "1" })
		if i < 0 || cards[i].S("comments", 0, "body") != c.body {
			t.Errorf("cards: %v", cards)
		}
	}
	// A closed ticket's comments can still be corrected or removed.
	w.Want(200, "PATCH", one, w.Owner, map[string]any{"state": "closed", "state_reason": "completed"})
	w.Want(200, "PATCH", path, w.Mira, map[string]any{"body": "Closed"})
	w.Want(204, "DELETE", path, w.Owner, nil)
	if status, _ := w.Patch(path, w.Mira, map[string]any{"body": "Gone"}); status != 404 {
		t.Errorf("editing a deleted comment: %d", status)
	}
	if status, _ := w.Delete(path, w.Owner); status != 404 {
		t.Errorf("deleting a deleted comment: %d", status)
	}
	if status, _ := w.Post(one+"/reactions", w.Rowan, map[string]any{"target_id": id, "reaction": "ack"}); status != 404 {
		t.Errorf("reacting to a deleted comment: %d", status)
	}
	if got := w.OK(one+"/comments", w.Mira).At("items"); !reflect.DeepEqual(got.V, []any{next.V}) {
		t.Errorf("comments: %v", got)
	}
	// The author can delete too; all entry indexes must remain consistent.
	w.Want(204, "DELETE", one+"/comments/"+next.S("id"), w.Rowan, nil)
	checkIndexesOffline(t, w)
}

func TestTicketLifecycleAndBoard(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	ticket := w.Ticket("Fix login")
	// Created at the start of new unless another lane is given.
	if ticket.S("key") != "1" || ticket.S("url") != w.URL+"/workspaces/acme/repos/demo/tickets/1" ||
		ticket.S("repository") != branviltest.Repo || ticket.S("lane") != "new" || ticket.S("state") != "open" {
		t.Errorf("created: %v", ticket)
	}

	// Undefined labels are refused with the defined ones listed.
	status, v := w.Post(ticketsPath(w), w.Mira, map[string]any{"title": "x", "labels": []string{"nope"}})
	branviltest.WantError(t, status, v, 400, "label_undefined", "an undefined label")
	if !strings.Contains(branviltest.J{V: v}.S("error", "message"), "bug") {
		t.Errorf("the refusal does not list the labels: %v", v)
	}

	// Created at the start of another lane of the workspace's board.
	if second := w.Want(201, "POST", ticketsPath(w), w.Mira, map[string]any{"title": "Second", "lane": "ready"}); second.S("lane") != "ready" {
		t.Errorf("second: %v", second)
	}

	// Assign, move to ready (placed after #2), comment, react.
	one := ticketsPath(w) + "/1"
	if got := w.Want(200, "PUT", one+"/assignee", w.Rowan, map[string]any{"name": "mira"}); got.S("assignee", "name") != "mira" {
		t.Errorf("assigned: %v", got)
	}
	w.Want(200, "PUT", one+"/board", w.Rowan, map[string]any{"lane": "ready", "after": branviltest.Repo + "#2"})
	c := w.Want(201, "POST", one+"/comments", w.Mira,
		map[string]any{"body": "Looking", "meta": map[string]any{"kind": "workflow_error", "routing": "suppress"}})
	if !strings.HasSuffix(c.S("url"), "/tickets/1#"+c.S("id")) {
		t.Errorf("comment url: %v", c)
	}
	w.Want(200, "POST", one+"/reactions", w.Rowan, map[string]any{"target_id": c.S("id"), "reaction": "ack"})
	if status, _ := w.Post(one+"/reactions", w.Rowan, map[string]any{"target_id": c.S("id"), "reaction": "heart"}); status != 400 {
		t.Errorf("an unknown reaction: %d", status)
	}
	// A reaction is taken back by its author only, and taking back twice is no error.
	w.Want(200, "POST", one+"/reactions", w.Mira, map[string]any{"target_id": c.S("id"), "reaction": "agree"})
	for range 2 {
		w.Want(204, "DELETE", one+"/reactions", w.Mira, map[string]any{"target_id": c.S("id"), "reaction": "agree"})
	}
	w.Want(204, "DELETE", one+"/reactions", w.Mira, map[string]any{"target_id": c.S("id"), "reaction": "ack"})
	comments := w.OK(one+"/comments", w.Mira)
	if want := []any{map[string]any{"author": "rowan", "reaction": "ack"}}; !reflect.DeepEqual(comments.At("items", 0, "reactions").V, want) {
		t.Errorf("reactions: %v", comments.At("items", 0, "reactions"))
	}

	// Cards: ready lane, ordered by rank, with comments; assignee=me filters.
	cards := w.OK("/workspaces/acme/board/cards?lane=ready", w.Mira)
	if got := keysOf(cards.At("items")); !slices.Equal(got, []string{"2", "1"}) {
		t.Errorf("ready: %v", got)
	}
	if cards.S("items", 1, "comments", 0, "meta", "routing") != "suppress" ||
		cards.S("items", 1, "comments", 0, "reactions", 0, "reaction") != "ack" {
		t.Errorf("card comments: %v", cards.At("items", 1, "comments"))
	}
	mine := w.OK("/workspaces/acme/board/cards?assignee=me&comments=none", w.Mira)
	if items := mine.Items("items"); len(items) != 1 || !reflect.DeepEqual(items[0].At("comments").V, []any{}) {
		t.Errorf("mine: %v", mine)
	}
	// Move #1 before #2.
	w.Put(one+"/board", w.Rowan, map[string]any{"lane": "ready", "before": branviltest.Repo + "#2"})
	if got := w.OK("/workspaces/acme/board/cards?lane=ready", w.Mira).S("items", 0, "key"); got != "1" {
		t.Errorf("the first ready card: %s", got)
	}

	// Close: state_changed, closed window lists it; reopen clears closed_at.
	since := w.OK(one, w.Mira).S("updated_at")
	closed := w.Want(200, "PATCH", one, w.Mira, map[string]any{"state": "closed", "state_reason": "not_planned"})
	if !closed.B("state_changed") || closed.S("ticket", "state_reason") != "not_planned" {
		t.Errorf("closed: %v", closed)
	}
	window := w.OK("/workspaces/acme/board/closed?since="+since, w.Mira)
	if window.S("items", 0, "label") != "#1" || window.S("items", 0, "kind") != "ticket" {
		t.Errorf("closed window: %v", window)
	}
	if _, v := w.Patch(one, w.Mira, map[string]any{"state": "closed"}); (branviltest.J{V: v}).At("state_changed").V != false {
		t.Errorf("closing again: %v", v)
	}
	_, v = w.Patch(one, w.Mira, map[string]any{"state": "open"})
	if reopened := (branviltest.J{V: v}); !reopened.Null("ticket", "closed_at") || !reopened.Null("ticket", "state_reason") {
		t.Errorf("reopened: %v", v)
	}

	// Conditional update with a stale revision.
	status, v = w.Patch(one, w.Mira, map[string]any{"title": "New", "revision": 1})
	branviltest.WantError(t, status, v, 409, "conflict", "a stale revision")

	// Lists filter by state and label.
	w.Patch(one, w.Mira, map[string]any{"add_labels": []string{"bug"}})
	if bugs := w.OK(ticketsPath(w)+"?label=bug", w.Mira).Items("items"); len(bugs) != 1 {
		t.Errorf("bugs: %v", bugs)
	}
	if all := w.OK(ticketsPath(w)+"?state=all", w.Mira).Items("items"); len(all) != 2 {
		t.Errorf("all: %v", all)
	}
}

func TestTicketsAreNumberedAndLabelledPerRepository(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	repo := w.Want(201, "POST", "/repos", w.Owner, map[string]any{"path": "acme/other", "labels": []string{"infra"}})
	if !reflect.DeepEqual(repo.At("labels").V, []any{"infra"}) {
		t.Errorf("labels: %v", repo.At("labels"))
	}
	other := "/repos/" + branviltest.Encode("acme/other") + "/tickets"
	// Pull requests are numbered on their own: the first ticket is still #1.
	w.PushChange("feature", "f.txt", "one\n")
	if n := w.OpenPull("feature", []any{}).N("number"); n != 1 {
		t.Errorf("the first pull request is #%v", n)
	}
	if key := w.Ticket("First here").S("key"); key != "1" {
		t.Errorf("the first ticket is #%s", key)
	}
	there := w.Want(201, "POST", other, w.Mira, map[string]any{"title": "First there", "labels": []string{"infra"}})
	if there.S("key") != "1" || there.S("repository") != "acme/other" ||
		there.S("url") != w.URL+"/workspaces/acme/repos/other/tickets/1" {
		t.Errorf("there: %v", there)
	}
	if key := w.Ticket("Second here").S("key"); key != "2" {
		t.Errorf("the second ticket is #%s", key)
	}
	for _, key := range []string{"01", "0", "x", "1x"} {
		if status, _ := w.Get(other+"/"+key, w.Mira); status != 404 {
			t.Errorf("%s: %d", key, status)
		}
	}

	// A ticket carries only labels of its own repository.
	status, v := w.Post(other, w.Mira, map[string]any{"title": "x", "labels": []string{"bug"}})
	branviltest.WantError(t, status, v, 400, "label_undefined", "another repository's label")
	if !strings.Contains(branviltest.J{V: v}.S("error", "message"), "infra") {
		t.Errorf("the refusal does not list the labels: %v", v)
	}
	status, v = w.Patch(other+"/1", w.Mira, map[string]any{"add_labels": []string{"bug"}})
	branviltest.WantError(t, status, v, 400, "label_undefined", "adding another repository's label")
	// The repository's labels are the owner's setting.
	settings := w.OK("/repos/acme%2Fother", w.Mira)
	change := map[string]any{"revision": settings.N("revision"), "labels": []string{"infra", "bug"}}
	if status, _ := w.Patch("/repos/acme%2Fother", w.Mira, change); status != 403 {
		t.Errorf("an agent changed the labels: %d", status)
	}
	w.Want(200, "PATCH", "/repos/acme%2Fother", w.Owner, change)
	w.Want(200, "PATCH", other+"/1", w.Mira, map[string]any{"add_labels": []string{"bug"}})

	// Cards of both repositories of the workspace share its board; a card is
	// named by its repository and number.
	for _, path := range []string{ticketsPath(w) + "/1", other + "/1"} {
		w.Want(200, "PUT", path+"/board", w.Mira, map[string]any{"lane": "ready"})
	}
	w.Want(200, "PUT", ticketsPath(w)+"/2/board", w.Mira, map[string]any{"lane": "ready", "before": "acme/other#1"})
	if got := cardRefs(w.OK("/workspaces/acme/board/cards?lane=ready", w.Mira)); !slices.Equal(got, []string{"acme/demo#2", "acme/other#1", "acme/demo#1"}) {
		t.Errorf("ready: %v", got)
	}
}

func TestWorkspacesHoldRepositoriesAndOneBoardEach(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	// Only the owner creates workspaces and repositories.
	if status, _ := w.Post("/workspaces", w.Mira, map[string]any{"name": "beta"}); status != 403 {
		t.Errorf("an agent created a workspace: %d", status)
	}
	beta := w.Want(201, "POST", "/workspaces", w.Owner, map[string]any{"name": "beta"})
	if !reflect.DeepEqual(beta.At("lanes").V, []any{"new", "ready", "in_progress", "done"}) {
		t.Errorf("lanes: %v", beta.At("lanes"))
	}
	if status, _ := w.Post("/workspaces", w.Owner, map[string]any{"name": "BETA"}); status != 409 {
		t.Errorf("a workspace differing in case: %d", status)
	}
	status, v := w.Post("/workspaces", w.Owner, map[string]any{"name": "a/b"})
	branviltest.WantError(t, status, v, 400, "invalid", "workspace name")
	var names []string
	for _, ws := range w.OK("/workspaces", w.Mira).Items("items") {
		names = append(names, ws.S("name"))
	}
	if !slices.Equal(names, []string{"acme", "beta"}) {
		t.Errorf("workspaces: %v", names)
	}
	if name := w.OK("/workspaces/beta", w.Mira).S("name"); name != "beta" {
		t.Errorf("beta: %s", name)
	}
	if status, _ := w.Get("/workspaces/nope", w.Mira); status != 404 {
		t.Errorf("a missing workspace: %d", status)
	}
	// A repository is `<workspace>/<name>` of an existing workspace, spelled
	// as the workspace is.
	for _, c := range []struct {
		token, path string
		status      int
	}{{w.Mira, "beta/x", 403}, {w.Owner, "nope/x", 404}, {w.Owner, "beta/team/x", 400}} {
		if status, v := w.Post("/repos", c.token, map[string]any{"path": c.path}); status != c.status {
			t.Errorf("%s: %d %v, not %d", c.path, status, v, c.status)
		}
	}
	if repo := w.Want(201, "POST", "/repos", w.Owner, map[string]any{"path": "BETA/x"}); repo.S("path") != "beta/x" {
		t.Errorf("the repository: %v", repo)
	}
	for _, c := range []struct {
		input  map[string]any
		status int
		code   string
	}{
		{map[string]any{"path": "beta/x"}, 409, "conflict"},
		{map[string]any{"path": "beta/new", "default_branch": "two words"}, 400, "invalid"},
		{map[string]any{"path": "beta/new", "labels": []string{" "}}, 400, "invalid"},
		{map[string]any{"path": "beta/new", "labels": []string{"bug", "bug"}}, 400, "invalid"},
	} {
		status, v := w.Post("/repos", w.Owner, c.input)
		branviltest.WantError(t, status, v, c.status, c.code, fmt.Sprint(c.input))
	}

	// A ticket goes on its own workspace's board only.
	w.Want(201, "POST", "/repos/"+branviltest.Encode("beta/x")+"/tickets", w.Mira, map[string]any{"title": "There", "lane": "ready"})
	w.Ticket("Here")
	one := ticketsPath(w) + "/1"
	board := one + "/board"
	if status, v := w.Put(board, w.Mira, map[string]any{"lane": "ready", "before": "beta/x#1"}); status != 404 {
		t.Errorf("placed before another workspace's card: %d %v", status, v)
	}
	w.Want(200, "PUT", board, w.Mira, map[string]any{"lane": "ready"})
	cards := func(ws string) []string { return cardRefs(w.OK("/workspaces/"+ws+"/board/cards", w.Mira)) }
	if got := cards("acme"); !slices.Equal(got, []string{"acme/demo#1"}) {
		t.Errorf("acme: %v", got)
	}
	if got := cards("beta"); !slices.Equal(got, []string{"beta/x#1"}) {
		t.Errorf("beta: %v", got)
	}
	// A ticket does not leave the board.
	for _, body := range []map[string]any{{}, {"lane": "unknown"}} {
		status, v := w.Put(board, w.Mira, body)
		branviltest.WantError(t, status, v, 400, "invalid", fmt.Sprint("a move to ", body))
	}
	if got := cards("acme"); !slices.Equal(got, []string{"acme/demo#1"}) {
		t.Errorf("acme: %v", got)
	}
	for _, title := range []string{"Second", "Third"} {
		w.Want(201, "POST", ticketsPath(w), w.Mira, map[string]any{"title": title, "lane": "ready"})
	}
	for _, c := range []struct {
		before, after string
		status        int
		code          string
	}{
		{"acme/demo#3", "acme/demo#1", 404, "not_found"},
		{"acme/demo#3", "acme/demo#2", 400, "invalid"},
	} {
		status, v := w.Put(board, w.Mira, map[string]any{"lane": "ready", "before": c.before, "after": c.after})
		branviltest.WantError(t, status, v, c.status, c.code, "invalid board anchors")
	}
	if got := cards("acme"); !slices.Equal(got, []string{"acme/demo#3", "acme/demo#2", "acme/demo#1"}) {
		t.Errorf("acme: %v", got)
	}
}

func TestTheBoardListsTheClosedItemsOfItsWorkspace(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	// A closed pull request and a closed ticket.
	w.PushChange("feature", "f.txt", "one\n")
	pull := w.OpenPull("feature", []any{})
	w.Want(200, "POST", fmt.Sprintf("%s/pulls/%d/close", w.RepoPath(), int(pull.N("number"))), w.Mira, map[string]any{})
	w.Ticket("Closed")
	w.Want(200, "PATCH", ticketsPath(w)+"/1", w.Mira, map[string]any{"state": "closed"})
	// The same in a repository of another workspace.
	w.Want(201, "POST", "/workspaces", w.Owner, map[string]any{"name": "beta"})
	w.Want(201, "POST", "/repos", w.Owner, map[string]any{"path": "beta/x"})
	w.PushTo("beta/x", "main")
	w.PushTo("beta/x", "feature")
	betaPulls := "/repos/" + branviltest.Encode("beta/x") + "/pulls"
	w.Want(201, "POST", betaPulls, w.Mira, map[string]any{"head": "feature", "title": "There"})
	w.Want(200, "POST", betaPulls+"/1/close", w.Mira, map[string]any{})
	betaTickets := "/repos/" + branviltest.Encode("beta/x") + "/tickets"
	w.Want(201, "POST", betaTickets, w.Mira, map[string]any{"title": "There"})
	w.Want(200, "PATCH", betaTickets+"/1", w.Mira, map[string]any{"state": "closed"})
	closed := func(ws string) []string {
		var urls []string
		for _, item := range w.OK("/workspaces/"+ws+"/board/closed", w.Mira).Items("items") {
			urls = append(urls, strings.TrimPrefix(item.S("url"), w.URL+"/"))
		}
		slices.Sort(urls)
		return urls
	}
	if got := closed("acme"); !slices.Equal(got, []string{"workspaces/acme/repos/demo/pulls/1", "workspaces/acme/repos/demo/tickets/1"}) {
		t.Errorf("acme: %v", got)
	}
	if got := closed("beta"); !slices.Equal(got, []string{"workspaces/beta/repos/x/pulls/1", "workspaces/beta/repos/x/tickets/1"}) {
		t.Errorf("beta: %v", got)
	}
}

func TestTicketStateAndDoneLaneMoveTogether(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	one := ticketsPath(w) + "/" + w.Ticket("Owner's moves").S("key")
	two := ticketsPath(w) + "/" + w.Ticket("Agent's moves").S("key")
	put := func(path, token, lane string) branviltest.J {
		t.Helper()
		return w.Want(200, "PUT", path+"/board", token, map[string]any{"lane": lane})
	}
	state := func(what string, v branviltest.J, lane, state string, reason any) {
		t.Helper()
		got := []any{v.At("lane").V, v.At("state").V, v.At("state_reason").V}
		if want := []any{lane, state, reason}; !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %v, not %v", what, got, want)
		}
	}

	w.Want(201, "POST", ticketsPath(w), w.Owner, map[string]any{"title": "Already ready", "lane": "ready"})
	for _, lane := range []string{"new", "in_progress", "done"} {
		put(one, w.Owner, lane)
		put(one, w.Owner, "ready")
		if first := w.OK("/workspaces/acme/board/cards?lane=ready", w.Owner).S("items", 0, "key"); first != "1" {
			t.Errorf("from %s: first in ready: %s", lane, first)
		}
	}

	// The owner's move into done closes as completed; into another lane reopens.
	state("the owner's move into done", put(one, w.Owner, "done"), "done", "closed", "completed")
	state("the owner's move out of done", put(one, w.Owner, "in_progress"), "in_progress", "open", nil)

	// The same board transitions apply to an agent.
	state("an agent's move into done", put(two, w.Mira, "done"), "done", "closed", "completed")
	state("an agent's move out of done", put(two, w.Mira, "ready"), "ready", "open", nil)

	// A state patch moves the card too; reordering closed cards keeps the reason.
	v := w.Want(200, "PATCH", one, w.Mira, map[string]any{"state": "closed", "state_reason": "not_planned"})
	state("closing as not planned", v.At("ticket"), "done", "closed", "not_planned")
	state("reordering a closed card", put(one, w.Owner, "done"), "done", "closed", "not_planned")
	v = w.Want(200, "PATCH", one, w.Owner, map[string]any{"state": "open"})
	state("reopening", v.At("ticket"), "new", "open", nil)

	w.Want(200, "PUT", two+"/assignee", w.Owner, map[string]any{"name": "mira"})
	v = w.Want(200, "PATCH", two, w.Mira, map[string]any{"state": "closed"})
	state("closing an assigned ticket", v.At("ticket"), "done", "closed", "completed")
	v = w.Want(200, "PATCH", two, w.Mira, map[string]any{"state": "open"})
	state("reopening an assigned ticket", v.At("ticket"), "in_progress", "open", nil)
	if _, ok := v.At("ticket", "started_at").V.(string); !ok {
		t.Errorf("started_at: %v", v.At("ticket", "started_at"))
	}
}

func TestDefineTicketLabels(t *testing.T) {
	w := branviltest.NewWorld(t, nil)
	path := ticketsPath(w)
	input := map[string]any{"title": "Search", "labels": []string{"UI"}, "define_labels": []string{"UI"}}
	w.Want(403, "POST", path, w.Mira, input)
	w.Want(201, "POST", path, w.Owner, input)
	change := map[string]any{"add_labels": []string{"UI", "search"}, "define_labels": []string{"UI", "search"}}
	w.Want(403, "PATCH", path+"/1", w.Mira, change)
	w.Want(200, "PATCH", path+"/1", w.Owner, change)
	got := w.OK(path+"/1", w.Mira)
	if !reflect.DeepEqual(got.At("labels").V, []any{"UI", "search"}) {
		t.Fatal(got)
	}
	w.Want(201, "POST", path, w.Mira, map[string]any{"title": "Reuse", "labels": []string{"UI", "search"}})
	w.Want(400, "PATCH", path+"/1", w.Owner, map[string]any{"add_labels": []string{"temp", "unknown"}, "define_labels": []string{"temp"}})
	w.Want(400, "POST", path, w.Mira, map[string]any{"title": "Rollback", "labels": []string{"temp"}})
}

func TestCommentEventsIdentifyTheAuthenticatedActor(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	ticket := w.Ticket("Task")
	w.PushChange("feature", "file", "change")
	pull := w.OpenPull("feature", []any{})
	events := w.Events(w.Owner)
	defer events.Close()
	for _, item := range []struct{ kind, path, id string }{
		{"ticket", ticketsPath(w) + "/" + ticket.S("key"), ticket.S("key")},
		{"pull", w.PullPath(number(pull)), fmt.Sprint(number(pull))},
	} {
		for actor, token := range map[string]string{"agent": w.Mira, "owner": w.Owner} {
			w.Want(201, "POST", item.path+"/comments", token, map[string]any{"body": "Comment"})
			events.Expect(map[string]any{"kind": item.kind, "path": branviltest.Repo, "id": item.id, "actor": actor})
		}
	}
}
