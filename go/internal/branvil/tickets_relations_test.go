package branvil_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/branvil/store"
)

func ticketsPath(w *branviltest.World) string { return w.RepoPath() + "/tickets" }

// pathOf is the API path of ticket t of the world's repository.
func pathOf(w *branviltest.World, t branviltest.J) string {
	return ticketsPath(w) + "/" + t.S("key")
}

// keysOf are the keys of the tickets in a relation list.
func keysOf(list branviltest.J) []string {
	keys := []string{}
	for _, r := range list.Items() {
		keys = append(keys, r.S("key"))
	}
	return keys
}

// assigned is how many open tickets the assignee filter name finds.
func assigned(w *branviltest.World, token, name string) int {
	return len(w.OK(ticketsPath(w)+"?assignee="+name, token).Items("items"))
}

// concurrently sends method to path once for each body at the same time
// and returns the statuses.
func concurrently(t *testing.T, s *branviltest.Server, method, path, token string, bodies []any) []int {
	t.Helper()
	statuses := make([]int, len(bodies))
	errs := make([]error, len(bodies))
	var wg sync.WaitGroup
	for i, body := range bodies {
		wg.Add(1)
		go func() {
			defer wg.Done()
			data, _ := json.Marshal(body)
			req, err := http.NewRequest(method, s.URL+branvil.APIPrefix+path, bytes.NewReader(data))
			if err != nil {
				errs[i] = err
				return
			}
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				errs[i] = err
				return
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			statuses[i] = resp.StatusCode
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	return statuses
}

// checkIndexesOffline runs the offline consistency check on the stopped world.
func checkIndexesOffline(t *testing.T, w *branviltest.World) {
	t.Helper()
	w.Stop()
	var out strings.Builder
	if err := branvil.Check(w.Data, &out); err != nil || !strings.Contains(out.String(), "indexes: ok") {
		t.Errorf("check: %v\n%s", err, out.String())
	}
}

func TestATicketHasAtMostOneAssignee(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	ticket := w.Ticket("One agent")
	if !ticket.Null("assignee") {
		t.Errorf("a new ticket's assignee: %v", ticket)
	}
	path := pathOf(w, ticket) + "/assignee"
	// Set.
	v := w.Want(200, "PUT", path, w.Rowan, map[string]any{"name": "mira"})
	if v.S("assignee", "name") != "mira" {
		t.Errorf("set: %v", v)
	}
	first := v.S("assignee", "assigned_at")
	if !strings.HasSuffix(first, "Z") {
		t.Errorf("assigned_at: %q", first)
	}
	if assigned(w, w.Mira, "mira") != 1 || assigned(w, w.Mira, "me") != 1 {
		t.Error("the assignee filter does not find the ticket")
	}

	// The same assignee again keeps assigned_at and the revision.
	again := w.Want(200, "PUT", path, w.Rowan, map[string]any{"name": "MIRA"})
	if again.S("assignee", "assigned_at") != first || again.N("revision") != v.N("revision") {
		t.Errorf("the same assignee again: %v, before %v", again, v)
	}

	// Another name replaces it with a new assigned_at.
	time.Sleep(5 * time.Millisecond)
	v = w.Want(200, "PUT", path, w.Rowan, map[string]any{"name": "rowan"})
	if v.S("assignee", "name") != "rowan" || v.S("assignee", "assigned_at") <= first || v.N("revision") <= again.N("revision") {
		t.Errorf("another assignee: %v", v)
	}
	if assigned(w, w.Mira, "mira") != 0 || assigned(w, w.Mira, "rowan") != 1 {
		t.Error("the assignee filter does not follow the replacement")
	}

	// Unknown members, unknown fields, and runners are refused.
	if st, _ := w.Put(path, w.Rowan, map[string]any{"name": "nobody"}); st != 404 {
		t.Errorf("an unknown member: %d", st)
	}
	if st, _ := w.Put(path, w.Rowan, map[string]any{"names": []string{"mira"}}); st != 400 {
		t.Errorf("an unknown field: %d", st)
	}
	runner := w.Member(w.Owner, "runner1", "runner")
	if st, _ := w.Put(path, runner, map[string]any{"name": "mira"}); st != 403 {
		t.Errorf("a runner: %d", st)
	}

	// Clear; clearing again is still 200 with the ticket.
	for range 2 {
		if v := w.Want(200, "DELETE", path, w.Rowan, nil); !v.Null("assignee") {
			t.Errorf("cleared: %v", v)
		}
	}
	if assigned(w, w.Mira, "rowan") != 0 {
		t.Error("a cleared assignee is still found")
	}

	// Concurrent assignments end with exactly one assignee, and the
	// filters agree with the record.
	names := []string{"mira", "rowan", "alice"}
	var bodies []any
	for range 5 {
		for _, name := range names {
			bodies = append(bodies, map[string]any{"name": name})
		}
	}
	for _, st := range concurrently(t, w.Server, "PUT", path, w.Rowan, bodies) {
		if st != 200 {
			t.Errorf("a concurrent assignment: %d", st)
		}
	}
	winner := w.OK(pathOf(w, ticket), w.Mira).S("assignee", "name")
	for _, name := range names {
		want := 0
		if name == winner {
			want = 1
		}
		if got := assigned(w, w.Mira, name); got != want {
			t.Errorf("%s: %d tickets, not %d (winner %q)", name, got, want, winner)
		}
	}
}

func TestConcurrentLabelChangesAreAllKeptAndIndexesMatch(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	path := pathOf(w, w.Ticket("Labels"))
	// Start with docs and ui; four writers race: two add, two remove.
	w.Patch(path, w.Mira, map[string]any{"add_labels": []string{"docs", "ui"}})
	ops := []any{
		map[string]any{"add_labels": []string{"bug"}},
		map[string]any{"add_labels": []string{"feature"}},
		map[string]any{"remove_labels": []string{"docs"}},
		map[string]any{"remove_labels": []string{"ui"}},
	}
	var bodies []any
	for range 5 {
		bodies = append(bodies, ops...)
	}
	for _, st := range concurrently(t, w.Server, "PATCH", path, w.Mira, bodies) {
		if st != 200 {
			t.Errorf("a concurrent label change: %d", st)
		}
	}
	var labels []string
	for _, l := range w.OK(path, w.Mira).Items("labels") {
		labels = append(labels, l.V.(string))
	}
	slices.Sort(labels)
	if !reflect.DeepEqual(labels, []string{"bug", "feature"}) {
		t.Errorf("labels: %v", labels)
	}
	// The label index agrees with the record.
	for label, n := range map[string]int{"bug": 1, "feature": 1, "docs": 0, "ui": 0} {
		if got := len(w.OK(ticketsPath(w)+"?label="+label, w.Mira).Items("items")); got != n {
			t.Errorf("label %s: %d tickets, not %d", label, got, n)
		}
	}

	// And the offline consistency check finds nothing to repair.
	checkIndexesOffline(t, w)
}

func TestCursorsIdsAndMemberKindsAreChecked(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	for i := range 5 {
		w.Ticket(fmt.Sprintf("T%d", i))
	}
	first := w.OK(ticketsPath(w)+"?limit=2", w.Mira)
	if len(first.Items("items")) != 2 {
		t.Errorf("the first page: %v", first)
	}
	cursor := first.S("next_cursor")
	if second := w.OK(ticketsPath(w)+"?limit=2&cursor="+cursor, w.Mira); second.S("items", 0, "key") != "3" {
		t.Errorf("the second page: %v", second)
	}
	// Follow to the end.
	var keys []string
	next := ""
	for {
		q := ""
		if next != "" {
			q = "&cursor=" + next
		}
		page := w.OK(ticketsPath(w)+"?limit=2"+q, w.Mira)
		keys = append(keys, keysOf(page.At("items"))...)
		if page.Null("next_cursor") {
			break
		}
		next = page.S("next_cursor")
	}
	if !reflect.DeepEqual(keys, []string{"1", "2", "3", "4", "5"}) {
		t.Errorf("all pages: %v", keys)
	}

	// A tampered cursor, a cursor of other conditions, and another member's
	// cursor are refused.
	tampered := "A" + cursor[1:]
	if strings.HasPrefix(cursor, "A") {
		tampered = "B" + cursor[1:]
	}
	for _, c := range []struct{ q, token string }{
		{"limit=2&cursor=" + tampered, w.Mira},
		{"limit=2&state=all&cursor=" + cursor, w.Mira},
		{"limit=2&cursor=" + cursor, w.Rowan},
		{"limit=2&cursor=garbage", w.Mira},
	} {
		st, v := w.Get(ticketsPath(w)+"?"+c.q, c.token)
		branviltest.WantError(t, st, v, 400, "invalid_cursor", c.q)
	}
	for _, query := range []string{"state=unknown", "limit=0"} {
		st, v := w.Get(ticketsPath(w)+"?"+query, w.Mira)
		branviltest.WantError(t, st, v, 400, "invalid", query)
	}
	board := "/workspaces/" + branviltest.WS + "/board/cards"
	for _, query := range []string{"state=unknown", "comments=unknown", "repair=unknown"} {
		st, v := w.Get(board+"?"+query, w.Mira)
		branviltest.WantError(t, st, v, 400, "invalid", query)
	}

	// A comment id of another ticket is not this ticket's.
	one := ticketsPath(w) + "/1"
	two := ticketsPath(w) + "/2"
	_, c := w.Post(one+"/comments", w.Mira, map[string]any{"body": "hi"})
	if st, v := w.Post(two+"/reactions", w.Mira, map[string]any{"target_id": branviltest.J{V: c}.At("id").V, "reaction": "ack"}); st != 404 {
		t.Errorf("a reaction to another ticket's comment: %d %v", st, v)
	}

	// A runner neither reads nor writes tickets; a bad token is 401.
	runner := w.Member(w.Owner, "runner1", "runner")
	if st, _ := w.Post(ticketsPath(w), runner, map[string]any{"title": "x"}); st != 403 {
		t.Errorf("a runner created a ticket: %d", st)
	}
	for _, c := range []struct {
		meta   any
		status int
		code   string
	}{
		{[]any{}, 400, "invalid"},
		{map[string]any{"detail": strings.Repeat("x", 4096)}, 413, "too_large"},
	} {
		st, v := w.Post(one+"/comments", w.Mira, map[string]any{"body": "Rejected", "meta": c.meta})
		branviltest.WantError(t, st, v, c.status, c.code, "comment metadata")
	}
	if st, _ := w.Get(one, runner); st != 403 {
		t.Errorf("a runner read a ticket: %d", st)
	}
	st, v := w.Get(one, "bvt_bad_token")
	branviltest.WantError(t, st, v, 401, "unauthorized", "a bad token")
	original := w.OK(one, w.Mira)
	for _, c := range [][2]string{{"state", "unknown"}, {"state_reason", "unknown"}, {"state_reason", "not_planned"}} {
		st, v := w.Patch(one, w.Mira, map[string]any{c[0]: c[1]})
		branviltest.WantError(t, st, v, 400, "invalid", c[0]+"="+c[1])
	}
	if got := w.OK(one, w.Mira); !reflect.DeepEqual(got.V, original.V) {
		t.Errorf("refused patches changed the ticket: %v", got)
	}
	// Members list: the owner's, with every member's kind.
	if st, _ := w.Get("/members", w.Mira); st != 403 {
		t.Errorf("an agent listed the members: %d", st)
	}
	member := func(name, kind string) any {
		return map[string]any{"name": name, "display_name": name, "kind": kind, "accounts": []any{}, "reviewers": []any{}, "avatar_url": nil}
	}
	want := []any{member("alice", "owner"), member("mira", "agent"), member("rowan", "agent"), member("runner1", "runner")}
	if got := w.OK("/members", w.Owner).At("items"); !reflect.DeepEqual(got.V, want) {
		t.Errorf("members: %v", got)
	}
}

func TestIdempotencyKeysReplayAndConflict(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	send := func(key string, body any) (int, branviltest.J) {
		data, _ := json.Marshal(body)
		req, err := http.NewRequest("POST", w.URL+branvil.APIPrefix+ticketsPath(w), bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+w.Mira)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", key)
		st, v := w.Do(req)
		return st, branviltest.J{V: v}
	}
	for _, c := range []struct {
		key, title string
		status     int
		code       string
	}{
		{strings.Repeat("x", 129), "Rejected", 400, "invalid"},
		{"large-request", strings.Repeat("x", 1<<20), 413, "too_large"},
	} {
		st, v := send(c.key, map[string]any{"title": c.title})
		branviltest.WantError(t, st, v.V, c.status, c.code, c.code)
	}

	st, a := send("create-1", map[string]any{"title": "Once"})
	if st != 201 {
		t.Fatalf("create: %d %v", st, a)
	}
	st, b := send("create-1", map[string]any{"title": "Once"})
	if st != 201 || b.S("key") != a.S("key") {
		t.Errorf("replay: %d %v, first %v", st, b, a)
	}
	if st, v := send("create-1", map[string]any{"title": "Other"}); st != 409 {
		t.Errorf("another request with the key: %d %v", st, v)
	}
	if n := len(w.OK(ticketsPath(w)+"?state=all", w.Mira).Items("items")); n != 1 {
		t.Errorf("%d tickets, not 1", n)
	}
}

func TestRelationsAreShownFromBothSidesAndNeverMakeTicketsWaitOnEachOther(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	parent := w.Ticket("Parent")
	a := w.Ticket("Child A")
	b := w.Ticket("Child B")
	blocker := w.Ticket("Blocker")
	patch := func(t branviltest.J, body any) (int, branviltest.J) {
		st, v := w.Patch(pathOf(w, t), w.Mira, body)
		return st, branviltest.J{V: v}
	}
	for _, child := range []branviltest.J{a, b} {
		if st, v := patch(child, map[string]any{"parent": parent.S("url")}); st != 200 || v.S("ticket", "parent", "key") != "1" {
			t.Errorf("a parent: %d %v", st, v)
		}
	}
	if st, v := patch(parent, map[string]any{"add_blocked_by": []any{blocker.S("url")}}); st != 200 || !reflect.DeepEqual(keysOf(v.At("ticket", "blocked_by")), []string{"4"}) {
		t.Errorf("a blocker: %d %v", st, v)
	}
	// Each side shows the other with its title and state.
	p := w.OK(pathOf(w, parent), w.Mira)
	if !reflect.DeepEqual(keysOf(p.At("children")), []string{"2", "3"}) ||
		p.S("children", 0, "title") != "Child A" || p.S("children", 0, "state") != "open" ||
		p.S("children", 0, "url") != a.S("url") {
		t.Errorf("the parent's children: %v", p.At("children"))
	}
	if got := keysOf(w.OK(pathOf(w, blocker), w.Mira).At("blocks")); !reflect.DeepEqual(got, []string{"1"}) {
		t.Errorf("the blocker blocks %v", got)
	}

	// Refused, changing nothing: a cycle of parents, a ticket that would wait
	// on itself (its own parent or blocker, a child blocked by its parent, a
	// blocker blocked by what it blocks, a parent made a child of its
	// blocker), a ticket of another workspace, a URL that is not a ticket of
	// this Branvil (another host, a ticket that is not there, a pull request).
	w.Post("/workspaces", w.Owner, map[string]any{"name": "beta"})
	w.Post("/repos", w.Owner, map[string]any{"path": "beta/x"})
	_, elsewhere := w.Post("/repos/"+branviltest.Encode("beta/x")+"/tickets", w.Mira, map[string]any{"title": "Elsewhere"})
	for _, c := range []struct {
		t    branviltest.J
		body map[string]any
	}{
		{parent, map[string]any{"parent": a.S("url")}},
		{parent, map[string]any{"parent": parent.S("url")}},
		{parent, map[string]any{"add_blocked_by": []any{parent.S("url")}}},
		{a, map[string]any{"add_blocked_by": []any{parent.S("url")}}},
		{blocker, map[string]any{"add_blocked_by": []any{parent.S("url")}}},
		{parent, map[string]any{"parent": blocker.S("url")}},
		{parent, map[string]any{"parent": branviltest.J{V: elsewhere}.S("url")}},
		{parent, map[string]any{"add_blocked_by": []any{"https://example.com/workspaces/acme/repos/demo/tickets/2"}}},
		{parent, map[string]any{"parent": w.URL + "/workspaces/acme/repos/demo/tickets/99"}},
		{parent, map[string]any{"parent": w.URL + "/workspaces/acme/repos/demo/pulls/1"}},
	} {
		before := w.OK(pathOf(w, c.t), w.Mira)
		st, v := patch(c.t, c.body)
		branviltest.WantError(t, st, v.V, 400, "invalid", fmt.Sprint(c.body))
		if got := w.OK(pathOf(w, c.t), w.Mira); !reflect.DeepEqual(got.V, before.V) {
			t.Errorf("%v changed the ticket: %v", c.body, got)
		}
	}
	// A parent and a blocker set together are checked together.
	child := w.Ticket("Child C")
	if st, v := patch(child, map[string]any{"parent": blocker.S("url"), "add_blocked_by": []any{parent.S("url")}}); st != 400 {
		t.Errorf("a parent and a blocker together: %d %v", st, v)
	}

	// Blocked: not started (into in_progress) while a blocker is open, by
	// anyone; once in progress it may still move within the lane.
	parentBoard := pathOf(w, parent) + "/board"
	for _, token := range []string{w.Mira, w.Owner} {
		st, v := w.Put(parentBoard, token, map[string]any{"lane": "in_progress"})
		branviltest.WantError(t, st, v, 409, "blocked", "started while blocked")
	}
	patch(blocker, map[string]any{"state": "closed", "state_reason": "not_planned"})
	w.Put(pathOf(w, a)+"/board", w.Mira, map[string]any{"lane": "in_progress"})
	if st, v := w.Put(parentBoard, w.Mira, map[string]any{"lane": "in_progress"}); st != 200 {
		t.Errorf("started once unblocked: %d %v", st, v)
	}
	patch(blocker, map[string]any{"state": "open"})
	if st, v := w.Put(parentBoard, w.Mira, map[string]any{"lane": "in_progress", "before": branviltest.Repo + "#2"}); st != 200 {
		t.Errorf("moved within in_progress: %d %v", st, v)
	}

	// An open child prevents completion through a state patch or a board move.
	// A not-planned close is still allowed.
	refused := func(st int, v any) {
		t.Helper()
		branviltest.WantError(t, st, v, 409, "children_open", "completed with an open child")
	}
	st, v := patch(parent, map[string]any{"state": "closed"})
	refused(st, v.V)
	if st, v := patch(parent, map[string]any{"state": "closed", "state_reason": "not_planned"}); st != 200 {
		t.Errorf("a not-planned close: %d %v", st, v)
	}
	st, v = patch(parent, map[string]any{"state_reason": "completed"})
	refused(st, v.V)
	patch(parent, map[string]any{"state": "open"})
	refused(w.Put(parentBoard, w.Owner, map[string]any{"lane": "done"}))
	refused(w.Put(parentBoard, w.Mira, map[string]any{"lane": "done"}))
	// A child closed as not planned is closed too.
	patch(a, map[string]any{"state": "closed"})
	patch(b, map[string]any{"state": "closed", "state_reason": "not_planned"})
	if st, v := patch(parent, map[string]any{"state": "closed"}); st != 200 || v.S("ticket", "state_reason") != "completed" {
		t.Errorf("completed with closed children: %d %v", st, v)
	}
	if p := w.OK(pathOf(w, parent), w.Mira); p.S("children", 1, "state_reason") != "not_planned" {
		t.Errorf("the not-planned child: %v", p.At("children"))
	}

	// Relations are taken back as they were given.
	patch(b, map[string]any{"parent": nil})
	patch(parent, map[string]any{"remove_blocked_by": []any{blocker.S("url")}})
	p = w.OK(pathOf(w, parent), w.Mira)
	if !reflect.DeepEqual(keysOf(p.At("children")), []string{"2"}) || len(keysOf(p.At("blocked_by"))) != 0 {
		t.Errorf("the relations taken back: %v", p)
	}
	if got := keysOf(w.OK(pathOf(w, blocker), w.Mira).At("blocks")); len(got) != 0 {
		t.Errorf("the blocker still blocks %v", got)
	}
	// Cards carry the relations too.
	cards := w.OK("/workspaces/"+branviltest.WS+"/board/cards?state=all&comments=none", w.Mira)
	i := slices.IndexFunc(cards.Items("items"), func(c branviltest.J) bool { return c.S("key") == "1" })
	if i < 0 || !reflect.DeepEqual(keysOf(cards.At("items", i, "children")), []string{"2"}) {
		t.Errorf("the parent's card: %v", cards)
	}

	// The offline check finds the relation index as the records imply.
	checkIndexesOffline(t, w)
}

// interactiveAsRead is whether ticket 1 is interactive, as its read, the
// board's cards, and rowan's mentions show it.
func interactiveAsRead(w *branviltest.World) []any {
	return []any{
		w.OK(ticketsPath(w)+"/1", w.Mira).At("interactive").V,
		w.OK("/workspaces/"+branviltest.WS+"/board/cards", w.Mira).At("items", 0, "interactive").V,
		w.OK("/workspaces/"+branviltest.WS+"/tickets?mentions=me", w.Rowan).At("items", 0, "interactive").V,
	}
}

func TestATicketIsInteractiveOnlyWhileAMemberSaysSo(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	if created := w.Ticket("Pair on it"); created.At("interactive").V != false {
		t.Errorf("a new ticket: %v", created)
	}
	one := ticketsPath(w) + "/1"
	w.Patch(one, w.Mira, map[string]any{"body": "@rowan"})
	if got := interactiveAsRead(w); !reflect.DeepEqual(got, []any{false, false, false}) {
		t.Errorf("before: %v", got)
	}
	for _, on := range []bool{true, false} {
		revision := w.OK(one, w.Mira).N("revision")
		v := w.Want(200, "PATCH", one, w.Rowan, map[string]any{"interactive": on})
		if v.At("ticket", "interactive").V != on || v.N("ticket", "revision") != revision+1 {
			t.Errorf("interactive %v: %v", on, v)
		}
		if got := interactiveAsRead(w); !reflect.DeepEqual(got, []any{on, on, on}) {
			t.Errorf("interactive %v as read: %v", on, got)
		}
	}
	// Setting it as it is changes nothing.
	revision := w.OK(one, w.Mira).N("revision")
	if _, v := w.Patch(one, w.Rowan, map[string]any{"interactive": false}); (branviltest.J{V: v}).N("ticket", "revision") != revision {
		t.Errorf("setting it as it is: %v", v)
	}
	if st, _ := w.Patch(one, w.Rowan, map[string]any{"interactive": "yes"}); st != 400 {
		t.Errorf("a string: %d", st)
	}
}

// interactiveAncestorAsRead is the key of the interactive ancestor of
// ticket t (nil for none), as its read and its card show it.
func interactiveAncestorAsRead(w *branviltest.World, t branviltest.J) []any {
	cards := w.OK("/workspaces/"+branviltest.WS+"/board/cards", w.Mira).Items("items")
	var card branviltest.J
	for _, c := range cards {
		if c.S("key") == t.S("key") {
			card = c
		}
	}
	return []any{
		w.OK(pathOf(w, t), w.Mira).At("interactive_ancestor", "key").V,
		card.At("interactive_ancestor", "key").V,
	}
}

// ticketTree is the tickets Top, Middle and Bottom, each the parent of the
// next.
func ticketTree(t *testing.T, w *branviltest.World) (top, middle, bottom branviltest.J) {
	t.Helper()
	top, middle, bottom = w.Ticket("Top"), w.Ticket("Middle"), w.Ticket("Bottom")
	for _, c := range [][2]branviltest.J{{middle, top}, {bottom, middle}} {
		w.Want(200, "PATCH", pathOf(w, c[0]), w.Mira, map[string]any{"parent": c[1].S("url")})
	}
	return top, middle, bottom
}

func TestATicketIsAPartOfTheInteractiveWorkOfItsNearestInteractiveAncestor(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	top, middle, bottom := ticketTree(t, w)
	set := func(ticket branviltest.J, on bool) {
		t.Helper()
		w.Want(200, "PATCH", pathOf(w, ticket), w.Rowan, map[string]any{"interactive": on})
	}
	want := func(ticket branviltest.J, key any) {
		t.Helper()
		if got := interactiveAncestorAsRead(w, ticket); !reflect.DeepEqual(got, []any{key, key}) {
			t.Errorf("the interactive ancestor of %s: %v, not %v", ticket.S("key"), got, key)
		}
	}
	want(bottom, nil)
	set(top, true)
	want(middle, "1")
	want(bottom, "1")
	// The nearest one is named; the ticket's own switch stays its own.
	set(middle, true)
	want(bottom, "2")
	if w.OK(pathOf(w, bottom), w.Mira).At("interactive").V != false {
		t.Error("the bottom ticket became interactive")
	}
	want(top, nil)
	set(middle, false)
	want(bottom, "1")
	// Leaving the tree leaves its interactive work.
	w.Patch(pathOf(w, middle), w.Mira, map[string]any{"parent": nil})
	want(bottom, nil)
}

func TestAnOpenTicketWithRelationsIsNeverNew(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	lane := func(ticket branviltest.J, want string) {
		t.Helper()
		if got := w.OK(pathOf(w, ticket), w.Mira).S("lane"); got != want {
			t.Errorf("%s is %s, not %s", ticket.S("title"), got, want)
		}
	}
	for _, relation := range []struct{ create, add, none string }{
		{"parent", "parent", "parent"},
		{"blocked_by", "add_blocked_by", "remove_blocked_by"},
	} {
		value := func(other branviltest.J) any {
			if relation.create == "parent" {
				return other.S("url")
			}
			return []string{other.S("url")}
		}
		// Filed as new with a relation: both sides are ready.
		named := w.Ticket("Named by a new ticket")
		made := w.Want(201, "POST", ticketsPath(w), w.Mira,
			map[string]any{"title": "Made", "lane": "new", relation.create: value(named)})
		if made.S("lane") != "ready" || !made.Null("assignee") {
			t.Errorf("made with %s: %v", relation.create, made)
		}
		lane(named, "ready")

		// Related later: both sides go to the start of ready, and the screens
		// are told of the other side too.
		from, to := w.Ticket("From"), w.Ticket("To")
		events := w.Events(w.Mira)
		w.Want(200, "PATCH", pathOf(w, from), w.Mira, map[string]any{relation.add: value(to)})
		events.Expect(map[string]any{"kind": "ticket", "id": to.S("key")}, map[string]any{"kind": "board", "path": "acme"})
		lane(from, "ready")
		lane(to, "ready")
		var ready []string
		for _, c := range w.OK("/workspaces/acme/board/cards?lane=ready", w.Mira).Items("items") {
			ready = append(ready, c.S("key"))
		}
		if first := ready[:2]; !slices.Contains(first, from.S("key")) || !slices.Contains(first, to.S("key")) {
			t.Errorf("the ready lane: %v", ready)
		}

		// Either side is refused as new, and reopened as ready.
		for _, side := range []branviltest.J{from, to} {
			st, v := w.Put(pathOf(w, side)+"/board", w.Mira, map[string]any{"lane": "new"})
			branviltest.WantError(t, st, v, 409, "ticket_related", "moved to new with a relation")
		}
		w.Want(200, "PATCH", pathOf(w, from), w.Mira, map[string]any{"state": "closed"})
		w.Want(200, "PATCH", pathOf(w, from), w.Mira, map[string]any{"state": "open"})
		lane(from, "ready")

		// A relation refused with a cycle moves neither side.
		fresh, other := w.Ticket("Fresh"), w.Ticket("Other")
		body := map[string]any{"add_blocked_by": []string{other.S("url"), fresh.S("url")}}
		if relation.create == "parent" {
			body = map[string]any{"parent": other.S("url"), "add_blocked_by": []string{fresh.S("url")}}
		}
		w.Want(400, "PATCH", pathOf(w, fresh), w.Mira, body)
		lane(fresh, "new")
		lane(other, "new")

		// Without relations it stays ready, and can be new again.
		none := map[string]any{relation.none: nil}
		if relation.create != "parent" {
			none[relation.none] = value(to)
		}
		w.Want(200, "PATCH", pathOf(w, from), w.Mira, none)
		lane(from, "ready")
		w.Want(200, "PUT", pathOf(w, from)+"/board", w.Mira, map[string]any{"lane": "new"})
		lane(from, "new")

		// A closed ticket stays closed, and counts as a relation.
		closed := w.Ticket("Closed")
		w.Want(200, "PATCH", pathOf(w, closed), w.Mira, map[string]any{"state": "closed"})
		w.Want(200, "PATCH", pathOf(w, from), w.Mira, map[string]any{relation.add: value(closed)})
		lane(closed, "done")
		lane(from, "ready")
	}
}

func TestARelationDoesNotChangeANewTicketOfAnArchivedRepository(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	w.Want(201, "POST", "/repos", w.Owner, map[string]any{"path": "acme/old", "labels": []string{}})
	old := "/repos/" + branviltest.Encode("acme/old")
	named := w.Want(201, "POST", old+"/tickets", w.Mira, map[string]any{"title": "Archived"})
	from := w.Ticket("From")
	w.Want(200, "PATCH", old, w.Owner, map[string]any{"revision": w.OK(old, w.Owner).At("revision").V, "archived": true})

	url := named.S("url")
	for _, c := range []struct {
		method, path string
		body         map[string]any
	}{
		{"POST", ticketsPath(w), map[string]any{"title": "Child", "parent": url}},
		{"POST", ticketsPath(w), map[string]any{"title": "Waiting", "blocked_by": []string{url}}},
		{"PATCH", pathOf(w, from), map[string]any{"parent": url}},
		{"PATCH", pathOf(w, from), map[string]any{"add_blocked_by": []string{url}}},
	} {
		if v := w.Want(409, c.method, c.path, w.Mira, c.body); v.S("error", "code") != "repo_archived" {
			t.Errorf("%s %v: %v", c.method, c.body, v)
		}
	}
	// Neither side changes, and no ticket is made.
	for path, before := range map[string]branviltest.J{old + "/tickets/" + named.S("key"): named, pathOf(w, from): from} {
		if after := w.OK(path, w.Mira); !reflect.DeepEqual(after.V, before.V) {
			t.Errorf("%s changed: %v, not %v", path, after, before)
		}
	}
	if got := keysOf(w.OK(ticketsPath(w), w.Mira).At("items")); !reflect.DeepEqual(got, []string{from.S("key")}) {
		t.Errorf("the tickets: %v", got)
	}
}

func TestCardsAwaitingAnInteractiveStart(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	create := func(title string, fields map[string]any) branviltest.J {
		t.Helper()
		fields["title"] = title
		return w.Want(201, "POST", ticketsPath(w), w.Mira, fields)
	}
	work := create("Work", map[string]any{"lane": "in_progress", "interactive": true})
	// A parent passes on interactive mode, but not the wait.
	child := create("Child", map[string]any{"parent": work.S("url"), "lane": "new"})
	bridge := create("Bridge", map[string]any{"interactive": true, "blocked_by": []string{child.S("url")}})
	direct := create("Direct", map[string]any{"interactive": true, "lane": "ready", "assignee": "mira"})
	automatic := w.Ticket("Automatic")
	want := func(keys ...string) {
		t.Helper()
		var got []string
		for _, c := range w.OK("/workspaces/acme/board/cards?state=all&comments=none", w.Mira).Items("items") {
			if c.B("awaiting_start") {
				got = append(got, c.S("key"))
			}
		}
		if !slices.Equal(got, keys) {
			t.Errorf("awaiting start: got %v, want %v", got, keys)
		}
	}
	want()
	w.Want(200, "PATCH", pathOf(w, work), w.Mira, map[string]any{
		"add_blocked_by": []string{bridge.S("url"), direct.S("url"), automatic.S("url")},
	})
	want(direct.S("key"), child.S("key"))
	w.Want(200, "PUT", pathOf(w, direct)+"/board", w.Mira, map[string]any{"lane": "in_progress"})
	want(child.S("key"))
	w.Want(200, "PATCH", pathOf(w, bridge), w.Mira, map[string]any{"state": "closed"})
	want()
	w.Want(200, "PATCH", pathOf(w, bridge), w.Mira, map[string]any{"state": "open"})
	w.Want(200, "PATCH", pathOf(w, child), w.Mira, map[string]any{"state": "closed"})
	want(bridge.S("key"))
	w.Want(200, "PUT", pathOf(w, work)+"/board", w.Mira, map[string]any{"lane": "ready"})
	want()
}

func TestAChangeOfATicketReachesTheViewsOfAllItsDescendants(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	top, _, _ := ticketTree(t, w)
	events := w.Events(w.Mira)
	w.Patch(pathOf(w, top), w.Rowan, map[string]any{"interactive": true})
	events.Expect(map[string]any{"kind": "ticket", "path": branviltest.Repo, "id": "3", "actor": "agent"})
}

func TestATicketMovesToAnotherRepositoryOfItsWorkspaceWithWhatNamesIt(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	w.Want(201, "POST", "/repos", w.Owner, map[string]any{"path": "acme/other", "labels": []string{"bug", "infra"}})
	w.Want(201, "POST", "/workspaces", w.Owner, map[string]any{"name": "beta"})
	w.Want(201, "POST", "/repos", w.Owner, map[string]any{"path": "beta/x", "labels": []string{}})
	other := "/repos/" + branviltest.Encode("acme/other") + "/tickets"
	w.Want(201, "POST", other, w.Mira, map[string]any{"title": "Already there"})
	parent := w.Ticket("Parent")
	moving := w.Ticket("Moving")
	waiting := w.Ticket("Waiting")
	req, err := http.NewRequest("POST", w.URL+branvil.APIPrefix+w.RepoPath()+"/attachments", strings.NewReader("\x89PNG\r\n\x1a\nrest"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+w.Mira)
	req.Header.Set("Content-Type", "image/png")
	st, uploaded := w.Do(req)
	if st != 201 {
		t.Fatalf("upload: %d %v", st, uploaded)
	}
	image := branviltest.J{V: uploaded}
	w.Want(200, "PATCH", pathOf(w, moving), w.Mira, map[string]any{
		"body":       "![image](" + image.S("url") + ")",
		"add_labels": []string{"bug", "docs"}, "parent": parent.S("url"),
	})
	w.Want(200, "PATCH", pathOf(w, waiting), w.Mira, map[string]any{"add_blocked_by": []any{moving.S("url")}})
	_, c := w.Post(pathOf(w, moving)+"/comments", w.Mira, map[string]any{"body": "@rowan look"})
	comment := branviltest.J{V: c}
	if st, _ := w.Post(pathOf(w, moving)+"/reactions", w.Rowan, map[string]any{"target_id": comment.At("id").V, "reaction": "ack"}); st != 200 {
		t.Errorf("a reaction: %d", st)
	}
	w.PushChange("linking", "l.txt", "l\n")
	linking := w.OpenPull("linking", []any{map[string]any{"url": moving.S("url"), "closes": false}})
	w.PushChange("closing", "c.txt", "c\n")
	closing := w.OpenPull("closing", []any{map[string]any{"url": waiting.S("url"), "closes": true}})
	to := func(path string) map[string]any { return map[string]any{"repository": path} }
	movePath := func(t branviltest.J) string { return pathOf(w, t) + "/repository" }
	revision := w.OK(pathOf(w, moving), w.Mira).N("revision")

	// Refusals change nothing.
	for _, c := range []struct {
		body   map[string]any
		status int
		code   string
	}{
		{to(branviltest.Repo), 400, "invalid"},
		{to("beta/x"), 400, "invalid"},
		{to("acme/nope"), 404, "not_found"},
		{map[string]any{"repository": "acme/other", "revision": 1}, 409, "conflict"},
	} {
		st, v := w.Put(movePath(moving), w.Mira, c.body)
		branviltest.WantError(t, st, v, c.status, c.code, fmt.Sprint(c.body))
	}
	st, v := w.Put(movePath(waiting), w.Mira, to("acme/other"))
	branviltest.WantError(t, st, v, 409, "move_closing_pull", "a ticket a pull request closes")
	if got := w.OK(pathOf(w, moving), w.Mira).N("revision"); got != revision {
		t.Errorf("refusals changed the revision: %v, not %v", got, revision)
	}

	moved := w.Want(200, "PUT", movePath(moving), w.Rowan, map[string]any{"repository": "acme/other", "revision": revision})
	ticket := moved.At("ticket")
	url := w.URL + "/workspaces/acme/repos/other/tickets/2"
	if ticket.S("url") != url || ticket.S("repository") != "acme/other" || ticket.S("key") != "2" {
		t.Errorf("the moved ticket's place: %v", ticket)
	}
	if !reflect.DeepEqual(ticket.At("labels").V, []any{"bug"}) || !reflect.DeepEqual(moved.At("removed_labels").V, []any{"docs"}) {
		t.Errorf("the moved ticket's labels: %v, removed %v", ticket.At("labels"), moved.At("removed_labels"))
	}
	if ticket.S("title") != moving.S("title") || ticket.S("lane") != "ready" {
		t.Errorf("the moved ticket's title and lane: %v", ticket)
	}
	if ticket.S("parent", "url") != parent.S("url") || ticket.S("blocks", 0, "url") != waiting.S("url") {
		t.Errorf("the moved ticket's relations: %v", ticket)
	}
	// The tickets that name it, and the pull request that links it, name its
	// new place.
	if got := w.OK(pathOf(w, parent), w.Mira).S("children", 0, "url"); got != url {
		t.Errorf("the parent's child: %s", got)
	}
	if got := w.OK(pathOf(w, waiting), w.Mira).S("blocked_by", 0, "url"); got != url {
		t.Errorf("the waiting ticket's blocker: %s", got)
	}
	pull := fmt.Sprintf("%s/pulls/%d", w.RepoPath(), int(linking.N("number")))
	if got := w.OK(pull, w.Mira).At("tickets"); !reflect.DeepEqual(got.V, []any{map[string]any{"url": url, "closes": false}}) {
		t.Errorf("the linking pull request's tickets: %v", got)
	}
	newPath := other + "/2"
	if got := w.OK(newPath+"/pulls", w.Mira).S("items", 0, "label"); got != fmt.Sprintf("!%d", int(linking.N("number"))) {
		t.Errorf("the moved ticket's pull request: %s", got)
	}
	comments := w.OK(newPath+"/comments", w.Mira)
	if !reflect.DeepEqual(comments.At("items", 0, "id").V, comment.At("id").V) || comments.S("items", 0, "reactions", 0, "reaction") != "ack" {
		t.Errorf("the moved ticket's comments: %v", comments)
	}
	// Its image stays where it was uploaded.
	if got := w.OK(newPath+"/attachments", w.Mira).S("items", 0, "url"); got != image.S("url") {
		t.Errorf("the moved ticket's attachment: %s", got)
	}
	if got := w.OK("/workspaces/"+branviltest.WS+"/tickets?mentions=me", w.Rowan).S("items", 0, "url"); got != url {
		t.Errorf("the mention: %s", got)
	}
	if got := keysOf(w.OK(other+"?label=bug", w.Mira).At("items")); !reflect.DeepEqual(got, []string{"2"}) {
		t.Errorf("labelled bug in acme/other: %v", got)
	}

	// Its old number leads to it, for reads and writes alike, and is not
	// given to another ticket.
	if got := w.OK(pathOf(w, moving), w.Mira).S("url"); got != url {
		t.Errorf("the old number: %s", got)
	}
	w.Want(201, "POST", pathOf(w, moving)+"/comments", w.Mira, map[string]any{"body": "by the old address"})
	if got := w.OK(newPath+"/comments", w.Mira).S("items", 1, "body"); got != "by the old address" {
		t.Errorf("a comment by the old address: %q", got)
	}
	// References to its old number lead to it too.
	rendered := w.Want(200, "POST", w.RepoPath()+"/markdown", w.Mira, map[string]any{"source": "#2 and " + moving.S("url")})
	if n := strings.Count(rendered.S("markdown"), `href="`+url+`"`); n != 2 {
		t.Errorf("%d links to the new place: %v", n, rendered)
	}
	// A pull request of the old repository that has not merged no longer
	// closes it once it moves, even if it is reopened.
	closingPath := fmt.Sprintf("%s/pulls/%d", w.RepoPath(), int(closing.N("number")))
	w.Want(200, "POST", closingPath+"/close", w.Owner, map[string]any{})
	movedWaiting := w.Want(200, "PUT", movePath(waiting), w.Mira, to("acme/other"))
	if got := w.OK(closingPath, w.Mira).At("tickets"); !reflect.DeepEqual(got.V, []any{map[string]any{"url": movedWaiting.S("ticket", "url"), "closes": false}}) {
		t.Errorf("the closing pull request's tickets: %v", got)
	}
	if key := w.Ticket("Next").S("key"); key != "4" {
		t.Errorf("the next ticket: %s", key)
	}
	back := w.Want(200, "PUT", newPath+"/repository", w.Mira, to(branviltest.Repo))
	if back.S("ticket", "key") != "5" {
		t.Errorf("moved back: %v", back)
	}
	for _, old := range []string{pathOf(w, moving), newPath} {
		if key := w.OK(old, w.Mira).S("key"); key != "5" {
			t.Errorf("%s leads to %s", old, key)
		}
	}
	// Short references and URLs of either old number link to its number
	// now, which differs from each of them.
	rendered = w.Want(200, "POST", "/repos/"+branviltest.Encode("acme/other")+"/markdown", w.Mira,
		map[string]any{"source": fmt.Sprintf("acme/demo#2, #2, %s and %s", url, moving.S("url"))})
	now := `href="` + w.URL + `/workspaces/acme/repos/demo/tickets/5"`
	if n := strings.Count(rendered.S("markdown"), now); n != 4 {
		t.Errorf("%d links to its number now: %v", n, rendered)
	}
	w.Stop()
	if err := branvil.Check(w.Data, io.Discard); err != nil {
		t.Errorf("check: %v", err)
	}
}

func TestAMoveReachesTheViewsOfAllItsDescendants(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	w.Want(201, "POST", "/repos", w.Owner, map[string]any{"path": "acme/other"})
	top, _, _ := ticketTree(t, w)
	events := w.Events(w.Mira)
	w.Want(200, "PUT", pathOf(w, top)+"/repository", w.Rowan, map[string]any{"repository": "acme/other"})
	events.Expect(map[string]any{"kind": "ticket", "path": branviltest.Repo, "id": "3", "actor": "agent"})
}

func TestARepairTicketStaysInTheRepositoryItRepairs(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	w.Want(201, "POST", "/repos", w.Owner, map[string]any{"path": "acme/other"})
	repair := w.Ticket("Repair main")
	// Repairs come from CI; the record is what one leaves.
	w.Stop()
	branviltest.EditRecords(t, branvil.Layout(w.Data).DB(), store.Tickets, func(v map[string]any) {
		v["repair"] = map[string]any{"jobs": []any{"test"}, "reported": strings.Repeat("0", 40)}
	})
	if err := branvil.Reindex(w.Data, io.Discard); err != nil {
		t.Fatal(err)
	}
	w.Restart()
	st, v := w.Put(pathOf(w, repair)+"/repository", w.Owner, map[string]any{"repository": "acme/other"})
	branviltest.WantError(t, st, v, 409, "move_repair", "a repair moved")
	if kept := w.OK(pathOf(w, repair), w.Owner); kept.S("repository") != branviltest.Repo || kept.S("key") != repair.S("key") {
		t.Errorf("the repair ticket: %v", kept)
	}
}

func TestATicketRecordsWhenItsWorkFirstStarted(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	ticket := w.Ticket("Work")
	if !ticket.Null("started_at") {
		t.Errorf("a new ticket: %v", ticket)
	}
	board := pathOf(w, ticket) + "/board"
	var started any
	for _, c := range []struct {
		lane    string
		started bool
	}{{"ready", false}, {"in_progress", true}, {"ready", true}, {"in_progress", true}} {
		moved := w.Want(200, "PUT", board, w.Mira, map[string]any{"lane": c.lane})
		if _, ok := moved.At("started_at").V.(string); ok != c.started {
			t.Errorf("%s: %v", c.lane, moved)
		}
		// Moving back and forth keeps the first start.
		if started == nil {
			started = moved.At("started_at").V
		} else if moved.At("started_at").V != started {
			t.Errorf("%s: started_at %v, not %v", c.lane, moved.At("started_at"), started)
		}
	}
}
