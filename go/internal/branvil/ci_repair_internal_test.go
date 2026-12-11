package branvil

import (
	"errors"
	"fmt"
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
		if !strings.Contains(ticket.Body, "main has not passed verification yet.") ||
			!strings.Contains(ticket.Body, "No default responder is chosen for this repository; repairer is its first active agent by person_id.") {
			t.Fatalf("initial repair evidence: %s", ticket.Body)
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
	var checks []Attempt
	if err := a.Store.Write(func(w *store.Writer) error {
		for _, name := range []string{"lint", "other"} {
			attempt, err := newJob(w, repo.ID, repo.Path, sha, "main", ptr(ciJob(name)), false, ciT0)
			if err != nil {
				return err
			}
			conclude(attempt, "failure", ptr("failed"), ciT0)
			if err := putAttempt(w, nil, attempt); err != nil {
				return err
			}
			checks = append(checks, *attempt)
		}
		pending.Failures = []failedJob{
			{Name: "test", Details: ptr("failure")},
			{Name: "lint", AttemptID: &checks[0].ID},
			{Name: "other", AttemptID: &checks[1].ID},
		}
		return w.Put(store.RepairPending, pending.key(), pending)
	}); err != nil {
		t.Fatal(err)
	}
	if err := a.sweepRepair(ctx, repo, pending); err != nil {
		t.Fatal(err)
	}
	if err := a.Store.Read(func(r *store.Reader) error {
		target := Target{Kind: "ticket", Repo: repo.ID, Number: 1}
		comments, err := store.PrefixAll[Comment](r, store.Comments, target.prefix())
		if err != nil {
			return err
		}
		if len(comments) != 1 {
			t.Fatalf("expected a single update comment: %v", comments)
		}
		root := a.BaseURL + repositoryPage(repo.Path)
		want := fmt.Sprintf("Verification of main failed again at %.7s.\n\n- Still failing after its failed jobs were retried: test — %s/commits/%s\n", sha, root, sha)
		for _, job := range checks {
			want += fmt.Sprintf("- New failing job: %s — %s/jobs/%s\n- Still failing after its failed jobs were retried: %s — %s/jobs/%s\n",
				job.Job.Name, root, job.ID, job.Job.Name, root, job.ID)
		}
		body := comments[0].Body
		if !strings.HasPrefix(body, want+"\n### lint\n") || !strings.Contains(body, "\n### other\n") || strings.Contains(body, "\n### test\n") {
			t.Fatalf("repair update: %q, want prefix %q and details for lint and other", body, want)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestARepairReportsALinkedMergeOnceItReachesTheFailingCommit(t *testing.T) {
	t.Parallel()
	a, repo := ciServiceApp(t)
	storedBare(t, a, repo, false)
	work := newWorkTree(t, a, "main")
	first := work.commit("first failure")
	before := work.commit("before linked merge")
	merged := work.commit("linked merge")
	after := work.commit("after linked merge")
	work.push(repo, after+":refs/heads/main")

	target := Target{Kind: "ticket", Repo: repo.ID, Number: 1}
	if err := a.Store.Write(func(w *store.Writer) error {
		ticket := &Ticket{Repo: repo.ID, Number: 1, Workspace: repo.Workspace, State: "open", Lane: "new",
			Rank: "0", Repair: &Repair{Jobs: []string{"test"}, Reported: first}}
		if err := writeTicket(w, nil, ticket); err != nil {
			return err
		}
		pull := &Pull{Repo: repo.ID, Number: 1, State: "closed", Merged: true, MergeSHA: &merged,
			Tickets: []TicketLink{{Local: &ItemID{repo.ID, 1}}}}
		return writePull(w, nil, pull)
	}); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		sha, reported, lane string
		comments            int
	}{{before, first, "new", 0}, {merged, merged, "ready", 1}, {after, merged, "ready", 1}} {
		pending := &repairPending{Repo: repo.ID, SHA: tc.sha, Failures: []failedJob{{Name: "test"}}}
		if err := a.Store.Write(func(w *store.Writer) error { return w.Put(store.RepairPending, pending.key(), pending) }); err != nil {
			t.Fatal(err)
		}
		if err := a.sweepRepairs(t.Context(), repo); err != nil {
			t.Fatal(err)
		}
		if err := a.Store.Read(func(r *store.Reader) error {
			ticket, err := openRepair(r, repo.ID, "")
			if err != nil {
				return err
			}
			if ticket == nil || ticket.Lane != tc.lane || ticket.Repair.Reported != tc.reported {
				t.Fatalf("after failure at %.7s: %v", tc.sha, ticket)
			}
			comments, err := store.PrefixAll[Comment](r, store.Comments, target.prefix())
			if err != nil {
				return err
			}
			if len(comments) != tc.comments {
				t.Fatalf("after failure at %.7s: %v, want %d comments", tc.sha, comments, tc.comments)
			}
			if len(comments) == 1 {
				want := fmt.Sprintf("Verification of main failed again at %.7s.\n\n- Still failing after !1 (linked here) was merged: test — %s/commits/%s\n",
					merged, a.BaseURL+repositoryPage(repo.Path), merged)
				if comments[0].Body != want {
					t.Fatalf("linked merge comment = %q, want %q", comments[0].Body, want)
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}
