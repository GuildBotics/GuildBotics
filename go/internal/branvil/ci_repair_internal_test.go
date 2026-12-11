package branvil

import (
	"errors"
	"strings"
	"testing"

	"guildbotics/go/internal/branvil/store"
)

func TestRepairRosterIsRefreshedBeforePendingWorkIsAssigned(t *testing.T) {
	t.Parallel()
	a, repo := ciServiceApp(t)
	storedBare(t, a, repo, false)
	work := newWorkTree(t, a, "main")
	work.write("broken.txt", "failure")
	sha := work.commit("broken")
	work.push(repo, sha+":refs/heads/main")
	ctx := t.Context()
	key := verificationKey(repo.ID, "")
	failures := []failedJob{{Name: "test", Details: ptr("failure")}}
	pending := &repairPending{Repo: repo.ID, SHA: sha, Failures: failures}
	if err := a.Store.Write(func(w *store.Writer) error {
		v := verification{SHA: sha, State: "failed", FailingSince: &sha, FailedJobs: failures}
		if err := w.Put(store.CIVerifications, key, &v); err != nil {
			return err
		}
		return w.Put(store.RepairPending, pending.key(), pending)
	}); err != nil {
		t.Fatal(err)
	}
	a.Config.ActiveAgents = func() (map[string]string, error) { return nil, errors.New("roster unavailable") }
	if err := a.sweepRepair(ctx, repo, pending); err == nil {
		t.Fatal("missing roster was treated as a successful repair assignment")
	}
	a.Config.ActiveAgents = func() (map[string]string, error) { return map[string]string{}, nil }
	if err := a.sweepRepair(ctx, repo, pending); err == nil || !strings.Contains(err.Error(), "No active agent") {
		t.Fatalf("empty roster: %v", err)
	}
	if ticket := must[*Ticket](t)(read(a.Store, func(r *store.Reader) (*Ticket, error) {
		return openRepair(r, repo.ID, "")
	})); ticket != nil {
		t.Fatalf("a repair found an assignee outside its roster: %v", ticket)
	}
	a.Config.ActiveAgents = func() (map[string]string, error) {
		return map[string]string{"repairer": "Repairer", "invalid name": "Invalid"}, nil
	}
	if err := a.sweepRepair(ctx, repo, pending); err != nil {
		t.Fatal(err)
	}
	if err := a.Store.Read(func(r *store.Reader) error {
		ticket, err := openRepair(r, repo.ID, "")
		if err != nil || ticket == nil || ticket.Assignee == nil || ticket.Assignee.Name != "repairer" || ticket.Lane != "ready" {
			t.Fatalf("repair after refreshing the roster: %v %v", ticket, err)
		}
		if queued, err := r.Exists(store.RepairPending, pending.key()); err != nil || queued {
			t.Fatalf("pending input was not consumed: %v %v", queued, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// Updating the existing repair does not need another roster read.
	a.Config.ActiveAgents = func() (map[string]string, error) { return nil, errors.New("roster unavailable again") }
	if err := a.Store.Write(func(w *store.Writer) error { return w.Put(store.RepairPending, pending.key(), pending) }); err != nil {
		t.Fatal(err)
	}
	if err := a.sweepRepair(ctx, repo, pending); err != nil {
		t.Fatal(err)
	}
}
