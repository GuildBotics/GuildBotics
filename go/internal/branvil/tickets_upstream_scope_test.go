package branvil_test

import (
	"testing"

	"guildbotics/go/internal/branvil/branviltest"
)

const upstreamIssue = "https://github.test/octo/demo/issues/7"

func TestATicketMovesOnlyWithoutAnUpstreamIssueWhichItsNewRepositoryThenChecks(t *testing.T) {
	t.Parallel()
	w, _ := githubWorld(t)
	configureUpstream(w)
	w.Want(201, "POST", "/repos", w.Owner, map[string]any{"path": "acme/other"})
	linked := w.Want(201, "POST", ticketsPath(w), w.Owner, map[string]any{"title": "Upstream", "upstream_issue": upstreamIssue})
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
	w, _ := githubWorld(t)
	configureUpstream(w)
	ticket := w.Want(201, "POST", ticketsPath(w), w.Owner, map[string]any{"title": "Upstream", "upstream_issue": upstreamIssue})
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
