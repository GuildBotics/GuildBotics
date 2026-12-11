package branvil_test

import (
	"net/http"
	"path/filepath"
	"testing"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
)

func TestIndependentServicesKeepTicketRelationsAndLifecycleIsolated(t *testing.T) {
	t.Parallel()
	start := func() *branviltest.Server {
		data := filepath.Join(t.TempDir(), "data")
		branviltest.Initialize(t, data, "owner")
		return branviltest.Start(t, data, &branvil.MemoryVault{})
	}
	first, second := start(), start()
	owner := branviltest.OwnerToken
	tickets := "/repos/" + branviltest.Encode("fixture/repo") + "/tickets"
	for _, s := range []*branviltest.Server{first, second} {
		s.Want(201, "POST", "/workspaces", owner, map[string]any{"name": "fixture"})
		s.Want(201, "POST", "/repos", owner, map[string]any{"path": "fixture/repo", "labels": []string{"bug"}})
		s.Want(201, "POST", "/members", owner, map[string]any{"name": "agent", "kind": "agent"})
		// ticket creates a ticket as the owner, assigns it and places it in
		// lane, and returns its URL.
		ticket := func(request map[string]any, assignee, lane string) string {
			key := s.Want(201, "POST", tickets, owner, request).S("key")
			if assignee != "" {
				s.Want(200, "PUT", tickets+"/"+key+"/assignee", owner, map[string]any{"name": assignee})
			} else {
				s.Want(200, "DELETE", tickets+"/"+key+"/assignee", owner, nil)
			}
			return s.Want(200, "PUT", tickets+"/"+key+"/board", owner, map[string]any{"lane": lane}).S("url")
		}
		blocker := ticket(map[string]any{"title": "Blocker"}, "", "done")
		parent := ticket(map[string]any{"title": "Parent", "interactive": true}, "", "ready")
		ticket(map[string]any{"title": "Child", "parent": parent, "blocked_by": []string{blocker}}, "agent", "in_progress")
		child := s.OK(tickets+"/3", owner)
		if child.S("lane") != "in_progress" || child.S("assignee", "name") != "agent" || child.S("parent", "url") != parent ||
			child.S("interactive_ancestor", "url") != parent || child.S("blocked_by", 0, "url") != blocker {
			t.Errorf("the child: %v", child)
		}
	}
	first.Stop()
	if resp, err := http.Get(first.URL + branvil.APIPrefix + "/health"); err == nil {
		resp.Body.Close()
		t.Errorf("the stopped service still answers: %d", resp.StatusCode)
	}
	second.Want(200, "GET", "/health", "", nil)
	if title := second.OK(tickets+"/3", owner).S("title"); title != "Child" {
		t.Errorf("the other service's child: %s", title)
	}
}
