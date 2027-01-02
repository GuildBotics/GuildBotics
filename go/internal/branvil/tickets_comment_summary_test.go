package branvil_test

import (
	"net/http"
	"testing"

	"guildbotics/go/internal/branvil/branviltest"
)

func TestNewCardsTellTheirCommentsWithoutTheirBodies(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	ticket := w.Ticket("Flaky")
	comment := func(token, body string) branviltest.J {
		t.Helper()
		return w.Want(http.StatusCreated, "POST", pathOf(w, ticket)+"/comments", token, map[string]any{"body": body})
	}
	// expect checks the card's summary: none without a last comment.
	expect := func(count float64, last *branviltest.J) {
		t.Helper()
		card := w.OK("/workspaces/"+branviltest.WS+"/board/cards?comments=none", w.Owner).At("items", 0)
		if len(card.Items("comments")) != 0 {
			t.Errorf("comments were given: %v", card)
		}
		var want any
		if last != nil {
			want = map[string]any{"count": count, "last_at": last.S("created_at")}
		}
		if got := card.At("comment_summary"); !same(got, branviltest.J{V: want}) {
			t.Errorf("comment_summary is %v, not %v", got, want)
		}
	}
	expect(0, nil)
	first := comment(w.Mira, "It failed again.")
	expect(1, &first)
	second := comment(w.Rowan, "And again.")
	expect(2, &second)
	w.Want(http.StatusNoContent, "DELETE", pathOf(w, ticket)+"/comments/"+second.S("id"), w.Rowan, nil)
	expect(1, &first)

	// Only New tickets tell them.
	w.Want(http.StatusOK, "PUT", pathOf(w, ticket)+"/board", w.Mira, map[string]any{"lane": "ready"})
	expect(0, nil)
}
