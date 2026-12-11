package branvil_test

import (
	"bytes"
	"maps"
	"testing"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/branvil/store"
)

const upstreamIssue = "https://github.test/octo/demo/issues/7"

// linkUpstreamIssue creates the ticket titled title as the owner and links it
// to upstreamIssue in its record, and returns its view as linked. Following
// an upstream and checking its issues are #639's, so the link is seeded.
func linkUpstreamIssue(t *testing.T, w *branviltest.World, title string) branviltest.J {
	t.Helper()
	created := w.Want(201, "POST", ticketsPath(w), w.Owner, map[string]any{"title": title})
	w.Stop()
	branviltest.EditRecords(t, branvil.Layout(w.Data).DB(), store.Tickets, func(r map[string]any) {
		if r["title"] == title {
			r["upstream_issue"] = upstreamIssue
		}
	})
	if err := branvil.Reindex(w.Data, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	w.Restart()
	got := w.OK(pathOf(w, created), w.Owner)
	// Only the link differs, and the url, which names the restarted server.
	linked := maps.Clone(created.V.(map[string]any))
	linked["upstream_issue"], linked["url"] = upstreamIssue, got.S("url")
	if !same(got, branviltest.J{V: linked}) {
		t.Fatalf("the seeded ticket is %v, not %v", got, linked)
	}
	return got
}

func TestATicketMovesOnlyWithoutAnUpstreamIssueWhichItsNewRepositoryThenChecks(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	w.Want(201, "POST", "/repos", w.Owner, map[string]any{"path": "acme/other"})
	linked := linkUpstreamIssue(t, w, "Upstream")
	toOther := map[string]any{"repository": "acme/other"}
	status, refusal := w.Put(pathOf(w, linked)+"/repository", w.Owner, toOther)
	branviltest.WantError(t, status, refusal, 409, "move_upstream_issue", "moving a ticket linked to an upstream issue")
	if got := w.OK(pathOf(w, linked), w.Owner); !same(got, linked) {
		t.Errorf("the refused move changed the ticket to %v", got)
	}
	plain := w.Ticket("Plain")
	w.Want(200, "PUT", pathOf(w, plain)+"/repository", w.Owner, toOther)
	// By its old address too, an issue is one of the repository it is in
	// now, which follows no upstream.
	status, v := w.Patch(pathOf(w, plain), w.Owner, map[string]any{"upstream_issue": upstreamIssue})
	branviltest.WantError(t, status, v, 400, "invalid", "an upstream issue of a repository without an upstream")
}

func TestTicketDeletionRefusesAnUpstreamIssueWithoutChangingIt(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	ticket := linkUpstreamIssue(t, w, "Upstream")
	path := ticketsPath(w) + "/1"
	status, refusal := w.Delete(path, w.Owner)
	branviltest.WantError(t, status, refusal, 409, "delete_upstream_issue", "deleting a ticket linked to an upstream issue")
	if got := w.OK(path, w.Owner); !same(got, ticket) {
		t.Errorf("the refused deletion changed the ticket to %v", got)
	}
	w.Want(200, "PATCH", path, w.Owner, map[string]any{"upstream_issue": nil})
	w.Want(204, "DELETE", path, w.Owner, nil)
	checkIndexesOffline(t, w)
}
