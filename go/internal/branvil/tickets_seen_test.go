package branvil_test

import (
	"net/http"
	"testing"

	"guildbotics/go/internal/branvil/branviltest"
)

func TestTheOwnerSeeingTicketsIsKeptWithoutChangingThem(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	const board = "/workspaces/" + branviltest.WS + "/board"
	ticket, other := w.Ticket("Seen"), w.Ticket("Not listed")
	seen := func(want bool) {
		t.Helper()
		for _, c := range w.OK(board+"/cards", w.Owner).Items("items") {
			if got := c.B("seen"); got != (want && c.S("key") == ticket.S("key")) {
				t.Errorf("%s: seen is %v", c.S("title"), got)
			}
		}
	}
	ref := func(key string) string { return branviltest.Repo + "#" + key }
	// One ticket is gone by the time the list it was in is recorded.
	body := map[string]any{"tickets": []string{ref("99"), ref(ticket.S("key"))}}

	// A member neither records it nor sees a ticket for the owner by reading it.
	w.OK(pathOf(w, ticket), w.Mira)
	status, answer := w.Put(board+"/seen", w.Mira, body)
	branviltest.WantError(t, status, answer, http.StatusForbidden, "forbidden", "a member")
	seen(false)

	before := w.OK(pathOf(w, ticket), w.Mira)
	events := w.Events(w.Owner)
	w.Want(http.StatusNoContent, "PUT", board+"/seen", w.Owner, body)
	events.Expect(map[string]any{"kind": "board", "path": branviltest.WS, "actor": "owner"})
	seen(true)
	if after := w.OK(pathOf(w, ticket), w.Mira); !same(before, after) {
		t.Errorf("seeing the ticket changed it: %v, not %v", after, before)
	}

	// Events arrive in order: by the other ticket's, one of this had come.
	w.Want(http.StatusOK, "PATCH", pathOf(w, other), w.Mira, map[string]any{"title": "Changed"})
	events.Expect(map[string]any{"kind": "ticket", "id": other.S("key")})
	if events.Received(map[string]any{"kind": "ticket", "id": ticket.S("key")}) {
		t.Error("seeing the ticket sent a ticket event")
	}

	// It stays seen through changes of the ticket and a restart.
	for _, lane := range []string{"ready", "new"} {
		w.Want(http.StatusOK, "PUT", pathOf(w, ticket)+"/board", w.Mira, map[string]any{"lane": lane})
	}
	w.Restart()
	seen(true)
}
