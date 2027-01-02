package branvil_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"guildbotics/go/internal/branvil/branviltest"
)

// ownerNotices are the messages the owner's webhook receives.
func ownerNotices(t *testing.T, w *branviltest.World) <-chan string {
	t.Helper()
	got := make(chan string, 16)
	hook := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		var body struct {
			Text string `json:"text"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		got <- body.Text
	}))
	t.Cleanup(hook.Close)
	w.Want(200, "PUT", "/admin/webhook", w.Owner, map[string]string{"url": hook.URL})
	return got
}

func TestClosingTheLastDependencyOfInteractiveWorkTellsTheOwnerOnce(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	notices := ownerNotices(t, w)
	create := func(title string, fields map[string]any) branviltest.J {
		t.Helper()
		fields["title"] = title
		return w.Want(201, "POST", ticketsPath(w), w.Mira, fields)
	}
	closeTicket := func(ticket branviltest.J, reason string) {
		t.Helper()
		w.Want(200, "PATCH", pathOf(w, ticket), w.Mira, map[string]any{"state": "closed", "state_reason": reason})
	}
	name := func(ticket branviltest.J) string {
		return branviltest.Repo + "#" + ticket.S("key") + " " + ticket.S("title")
	}
	// Notices are sent in the background: whatever an earlier closing sent
	// wrongly is found by stopping the service, which waits for them.
	want := func(parts ...string) string {
		t.Helper()
		text := <-notices
		for _, part := range parts {
			if !strings.Contains(text, part) {
				t.Errorf("the notice lacks %q:\n%s", part, text)
			}
		}
		return text
	}

	first, last := create("First part", map[string]any{}), create("Last part", map[string]any{})
	talk := create("Try the device", map[string]any{"interactive": true, "blocked_by": []string{first.S("url"), last.S("url")}})
	work := create("Ship it", map[string]any{"lane": "in_progress"})
	w.Want(200, "PATCH", pathOf(w, work), w.Mira, map[string]any{"add_blocked_by": []string{talk.S("url")}})
	create("Automatic", map[string]any{"blocked_by": []string{first.S("url")}})
	closeTicket(first, "completed")
	closeTicket(last, "not_planned")
	text := want(name(talk), talk.S("url"), name(last), name(work))
	if strings.Contains(text, name(first)) {
		t.Errorf("the notice names a dependency closed before:\n%s", text)
	}
	if n := sameNotice(t, w, "startable", text); !strings.Contains(n.S("title"), name(talk)) || n.S("url") != talk.S("url") {
		t.Errorf("the notice of one ticket: %v", n)
	}

	// A merge closing several dependencies sends one notice. Interactive work
	// is inherited from a parent, and moving a card to done closes it too.
	one, two := create("One", map[string]any{}), create("Two", map[string]any{})
	parent := create("Pair on it", map[string]any{"interactive": true})
	child := create("A part of it", map[string]any{"parent": parent.S("url"), "blocked_by": []string{one.S("url"), two.S("url")}})
	other := create("Another check", map[string]any{"interactive": true, "blocked_by": []string{two.S("url")}})
	w.PushChange("feature", "f.txt", "one\n")
	w.OpenPull("feature", []any{
		map[string]any{"url": one.S("url"), "closes": true},
		map[string]any{"url": two.S("url"), "closes": true},
	})
	w.Want(200, "POST", landPath(w, 1)+"/merge", w.Owner, mergeInputFor(w.OK(landPath(w, 1), w.Owner)))
	text = want(name(child), child.S("url"), name(one), name(two), name(other), other.S("url"))
	if n := sameNotice(t, w, "startable", text); n.S("title") != "2 interactive tickets can go ahead" || n.S("url") != "" {
		t.Errorf("the notice of two tickets: %v", n)
	}

	w.Want(200, "PATCH", pathOf(w, talk), w.Mira, map[string]any{"add_blocked_by": []string{other.S("url")}})
	w.Want(200, "PUT", pathOf(w, other)+"/board", w.Mira, map[string]any{"lane": "done"})
	want(name(talk), name(other))

	if got := shownNotices(w, "acme"); len(got) != 3 {
		t.Errorf("the screen shows %v", got)
	}
	w.Stop()
	if len(notices) != 0 {
		t.Errorf("an unexpected notice:\n%s", <-notices)
	}
}

// A failed notice must not hold up or refuse the closing itself.
func TestAFailedStartableNoticeLeavesTheDependencyClosed(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	release := make(chan struct{})
	hook := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, _ *http.Request) {
		<-release
		out.WriteHeader(http.StatusInternalServerError)
	}))
	defer hook.Close()
	w.Want(200, "PUT", "/admin/webhook", w.Owner, map[string]string{"url": hook.URL})
	part := w.Ticket("Part")
	w.Want(201, "POST", ticketsPath(w), w.Mira, map[string]any{
		"title": "Try it", "interactive": true, "blocked_by": []string{part.S("url")},
	})
	w.Want(200, "PATCH", pathOf(w, part), w.Mira, map[string]any{"state": "closed"})
	close(release)
	if got := w.OK(ticketsPath(w)+"?state=closed", w.Mira).Items("items"); !slices.ContainsFunc(got, func(j branviltest.J) bool { return j.S("key") == part.S("key") }) {
		t.Errorf("the dependency is not closed: %v", got)
	}
}
