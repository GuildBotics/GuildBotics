package branvil

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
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
			Rank: "0|002", Repair: &Repair{Jobs: []string{"test"}, Reported: first}}
		if err := writeTicket(w, nil, ticket); err != nil {
			return err
		}
		other := &Ticket{Repo: repo.ID, Number: 2, Workspace: repo.Workspace, State: "open", Lane: "ready", Rank: "0|001"}
		if err := writeTicket(w, nil, other); err != nil {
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
			if tc.lane == "ready" && ticket.Rank >= "0|001" {
				t.Fatalf("repair returned behind ordinary ticket: %q", ticket.Rank)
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

// repairFixture is repo_1, verified at base and failing test at the last of
// commits, each the merge of pull request i+1 once merged is called.
type repairFixture struct {
	t       *testing.T
	a       *App
	repo    *Repo
	base    string
	commits []string
	pending *repairPending
}

func newRepairFixture(t *testing.T, commits int) *repairFixture {
	t.Helper()
	a, repo := ciServiceApp(t)
	storedBare(t, a, repo, false)
	work := newWorkTree(t, a, "main")
	f := &repairFixture{t: t, a: a, repo: repo, base: work.commit("verified")}
	for i := range commits {
		f.commits = append(f.commits, work.commit(fmt.Sprintf("change %d", i+1)))
	}
	sha := f.commits[commits-1]
	work.push(repo, sha+":refs/heads/main")
	failures := []failedJob{{Name: "test", Details: ptr("failure")}}
	f.pending = &repairPending{Repo: repo.ID, SHA: sha, Failures: failures}
	f.write(func(w *store.Writer) error {
		v := verification{SHA: sha, State: "failed", FailingSince: &sha, FailedJobs: failures,
			LastVerified: &verifiedCommit{SHA: f.base, At: ciT0}}
		return w.Put(store.CIVerifications, verificationKey(repo.ID, ""), &v)
	})
	return f
}

func (f *repairFixture) write(fn func(w *store.Writer) error) {
	f.t.Helper()
	if err := f.a.Store.Write(fn); err != nil {
		f.t.Fatal(err)
	}
}

// members inserts members of kind.
func (f *repairFixture) members(kind MemberKind, names ...string) {
	f.t.Helper()
	f.write(func(w *store.Writer) error {
		for _, name := range names {
			if _, err := InsertMember(w, NewMember{Name: name, Kind: kind}); err != nil {
				return err
			}
		}
		return nil
	})
}

// merged records commit i as the merge of pull request i+1 by author, of
// head heads[i] when given.
func (f *repairFixture) merged(i int, author string, head *string) {
	f.t.Helper()
	f.write(func(w *store.Writer) error {
		old, err := getRecord[Pull](&w.Reader, store.Pulls, itemKey(f.repo.ID, uint64(i+1)))
		if err != nil {
			return err
		}
		return writePull(w, old, &Pull{Repo: f.repo.ID, Number: uint64(i + 1), Title: fmt.Sprintf("Change %d", i+1),
			State: "closed", Merged: true, Author: author, Head: "feature", Base: "main", Reviewers: []string{},
			Tickets: []TicketLink{}, Labels: []string{}, ReviewedBy: []string{}, CreatedAt: ciT0, UpdatedAt: ciT0,
			MergedAt: ptr(ciT0), MergeSHA: &f.commits[i], MergedHead: head, Revision: 1})
	})
	// The fixture writes historical records directly, as on startup.
	if err := f.a.Store.Read(f.a.merges.load); err != nil {
		f.t.Fatal(err)
	}
}

// sweep queues the failure and sweeps it, giving the open repair.
func (f *repairFixture) sweep() *Ticket {
	f.t.Helper()
	f.write(func(w *store.Writer) error { return w.Put(store.RepairPending, f.pending.key(), f.pending) })
	if err := f.a.sweepRepair(f.t.Context(), f.repo, f.pending); err != nil {
		f.t.Fatal(err)
	}
	return must[*Ticket](f.t)(read(f.a.Store, func(r *store.Reader) (*Ticket, error) { return openRepair(r, f.repo.ID, "") }))
}

// pass closes the open repairs as a passing verification does.
func (f *repairFixture) pass() {
	f.t.Helper()
	f.write(func(w *store.Writer) error { _, err := closeRepairs(w, f.repo, "", "passed0"); return err })
}

func (f *repairFixture) comments(t *Ticket) []Comment {
	f.t.Helper()
	target := Target{Kind: "ticket", Repo: t.Repo, Number: t.Number}
	return must[[]Comment](f.t)(read(f.a.Store, func(r *store.Reader) ([]Comment, error) {
		return store.PrefixAll[Comment](r, store.Comments, target.prefix())
	}))
}

// A new repair goes to an active agent only: the author of the range's
// first pull request, else the chosen responder, else the first active
// agent; it takes over from nobody, so no comment is written.
func TestARepairIsAssignedOnlyToAnActiveAgentWithoutATakeover(t *testing.T) {
	t.Parallel()
	f := newRepairFixture(t, 1)
	f.members(MemberOwner, "owner")
	f.members(MemberAgent, "absent", "bob", "alice")
	f.members(MemberRunner, "runner")
	f.a.Config.ActiveAgents = func() (map[string]string, error) { return map[string]string{"bob": "Bob", "alice": "Alice"}, nil }
	for _, c := range []struct{ author, responder, want string }{
		{"bob", "absent", "bob"},
		{"absent", "bob", "bob"},
		{"owner", "absent", "alice"},
		{"runner", "owner", "alice"},
	} {
		f.write(func(w *store.Writer) error {
			f.repo.Responder = &c.responder
			return w.Put(store.Repos, idKey(f.repo.ID), f.repo)
		})
		f.merged(0, c.author, nil)
		ticket := f.sweep()
		if ticket == nil || ticket.Assignee == nil || ticket.Assignee.Name != c.want {
			t.Fatalf("pull request by %s, responder %s: %v, want %s", c.author, c.responder, ticket, c.want)
		}
		if comments := f.comments(ticket); len(comments) != 0 {
			t.Fatalf("a new repair has comments: %v", comments)
		}
		f.pass()
	}
}

// A repair's notice waits until the webhook accepts it, survives the
// repair's closing, and is sent once.
func TestARepairNoticeIsKeptUntilTheWebhookAcceptsItAndSentOnce(t *testing.T) {
	t.Parallel()
	f := newRepairFixture(t, 2)
	f.members(MemberAgent, "agent")
	f.merged(0, "agent", nil)
	ticket := f.sweep()
	sha := f.pending.SHA
	want := fmt.Sprintf("Main verification failed: acme/demo main %.7s (test)\nRange: %.7s..%.7s, 1 pull request(s): !1\n"+
		"Repair ticket: %s, assigned to agent", sha, f.base, sha, ticketURL(f.a.BaseURL, f.repo, ticket.Number))
	if ticket.Repair.Notice == nil || *ticket.Repair.Notice != want {
		t.Fatalf("notice: %v, want %q", ticket.Repair.Notice, want)
	}
	unnotified := func() int {
		return len(must[[][]byte](t)(read(f.a.Store, func(r *store.Reader) ([][]byte, error) {
			return r.PrefixKeys(store.IxRepairUnnotified, nil)
		})))
	}
	sweep := func() { _ = f.a.sweepRepairNotices(t.Context()) }
	sweep()
	if unnotified() != 1 {
		t.Fatal("a notice without a webhook was dropped")
	}
	var mu sync.Mutex
	var texts []string
	received := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(texts)
	}
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var notice struct {
			Text string `json:"text"`
		}
		if err := json.NewDecoder(r.Body).Decode(&notice); err != nil {
			t.Error(err)
		}
		mu.Lock()
		defer mu.Unlock()
		if texts = append(texts, notice.Text); len(texts) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer hook.Close()
	if err := f.a.secrets.Vault.Set(f.a.secrets.Webhook(), hook.URL); err != nil {
		t.Fatal(err)
	}
	sweep()
	if len(received()) != 1 || unnotified() != 1 {
		t.Fatalf("a refused notice: %q sent, %d kept", received(), unnotified())
	}
	f.pass()
	sweep()
	sweep()
	if got := received(); len(got) != 2 || got[1] != want || unnotified() != 0 {
		t.Fatalf("notices %q, %d kept", got, unnotified())
	}
	closed := must[*Ticket](t)(read(f.a.Store, func(r *store.Reader) (*Ticket, error) {
		return getRecord[Ticket](r, store.Tickets, itemKey(f.repo.ID, ticket.Number))
	}))
	if closed.State != "closed" || closed.Repair.Notice != nil {
		t.Fatalf("delivered repair: %v", closed)
	}
	// Without a verified commit the range is the failing commit alone, not
	// a merge.
	f.write(func(w *store.Writer) error {
		v := verification{SHA: sha, State: "failed", FailingSince: &sha, FailedJobs: f.pending.Failures}
		return w.Put(store.CIVerifications, verificationKey(f.repo.ID, ""), &v)
	})
	second := f.sweep()
	if second == nil || second.Repair.Notice == nil ||
		!strings.Contains(*second.Repair.Notice, fmt.Sprintf("\nRange: no verified commit..%.7s, 0 pull request(s): \n", sha)) {
		t.Fatalf("notice without a verified commit: %v", second)
	}
	sweep()
	if len(received()) != 3 || unnotified() != 0 {
		t.Fatalf("second notice: %q, %d kept", received(), unnotified())
	}
}

// A repair's range names what each merged head's attempt of the failed job
// shows: no record, its conclusion, a skip by paths or to post-merge, or a
// result reused by the same contents of paths; a reuse of the same tree
// shows the conclusion.
func TestARepairRangeShowsHowEachMergedHeadRanTheFailedJob(t *testing.T) {
	t.Parallel()
	f := newRepairFixture(t, 6)
	f.members(MemberAgent, "agent")
	heads := []string{"none", "failed", "paths", "post-merge", "paths-reuse", "tree-reuse"}
	for i := range heads {
		f.merged(i, "agent", &heads[i])
	}
	f.write(func(w *store.Writer) error {
		source := reg("source", "source", "test")
		source.Tree = ptr("same-tree")
		attempts := map[string]*Attempt{}
		for _, r := range []Registration{source, reg("failed", "failed", "test"), reg("paths", "paths", "test"),
			reg("post-merge", "post-merge", "test"), reg("paths-reuse", "paths-reuse", "test"), reg("tree-reuse", "tree-reuse", "test")} {
			if r.SHA == "tree-reuse" {
				r.Tree = source.Tree
			}
			if _, err := Register(w, r, 100, ciT0); err != nil {
				return err
			}
			all, err := AttemptsOf(&w.Reader, f.repo.ID, r.SHA)
			if err != nil {
				return err
			}
			attempts[r.SHA] = &all[0]
		}
		for sha, a := range attempts {
			old := *a
			switch sha {
			case "failed":
				conclude(a, "failure", nil, ciT0)
			case "paths":
				a.PathSkip = &PathSkip{Reason: SkipPaths}
			case "post-merge":
				a.PathSkip = &PathSkip{Reason: SkipPostMerge}
			default:
				conclude(a, "success", nil, ciT0)
				if sha != "source" {
					a.ReusedFrom = &attempts["source"].ID
				}
			}
			if err := putAttempt(w, &old, a); err != nil {
				return err
			}
		}
		return nil
	})
	body := f.sweep().Body
	for i, want := range []string{"No record", "failure", "Skipped by paths", "Post-merge only",
		"reused source (same contents of paths)", "success"} {
		row := fmt.Sprintf("| [%.7s](", f.commits[i])
		at := strings.Index(body, row)
		if at < 0 {
			t.Fatalf("no row for %s: %s", heads[i], body)
		}
		if line, _, _ := strings.Cut(body[at:], "\n"); !strings.HasSuffix(line, " | "+want+" |") {
			t.Errorf("%s: %q, want %q", heads[i], line, want)
		}
	}
}

// A narrowing's hint goes to the open repair as one comment, whether the
// narrowing concluded before the repair was created or after; a narrowing
// without a verdict, or without an open repair, adds none, and no hint
// changes the ticket.
func TestNarrowingHintsAreCommentedOnceOnTheOpenRepairOnly(t *testing.T) {
	t.Parallel()
	f := newRepairFixture(t, 1)
	f.members(MemberAgent, "agent")
	f.merged(0, "agent", nil)
	sha := f.pending.SHA
	f.pending.Failures = []failedJob{{Name: "test"}, {Name: "lint"}, {Name: "unit"}}
	pass, fail, lost := narrowResult{Outcome: "success", Probe: true}, narrowResult{Outcome: "failure", Probe: true},
		narrowResult{Outcome: "cancelled", Probe: true}
	// narrow starts a narrowing of job whose probes at the verified commit
	// gave base; the failing commit failed twice.
	narrow := func(job string, base ...narrowResult) {
		f.write(func(w *store.Writer) error {
			return putNarrowing(w, &narrowing{Repo: f.repo.ID, Base: f.base, Job: job, FailedSHA: sha,
				Commits: []string{f.base, sha}, HistoryReady: true, Results: [][]narrowResult{base, {{Outcome: "failure"}, fail}},
				Conclusion: "running", StartedAt: ciT0})
		})
		if err := f.a.advanceNarrowings(t.Context(), f.repo); err != nil {
			t.Fatal(err)
		}
	}
	hints := func(ticket *Ticket) []Comment {
		return slices.DeleteFunc(f.comments(ticket), func(c Comment) bool { return c.Meta == nil })
	}
	narrow("test", pass, pass)
	if comments := must[[]Comment](t)(read(f.a.Store, func(r *store.Reader) ([]Comment, error) {
		return store.PrefixAll[Comment](r, store.Comments, nil)
	})); len(comments) != 0 {
		t.Fatalf("a hint without a repair: %v", comments)
	}
	ticket := f.sweep()
	found := hints(ticket)
	var meta map[string]map[string]string
	if len(found) != 1 || found[0].Author != "branvil" || json.Unmarshal(*found[0].Meta, &meta) != nil ||
		meta["repair_hint"]["sha"] != sha || meta["repair_hint"]["job"] != "test" ||
		!strings.HasPrefix(found[0].Body, fmt.Sprintf("Hint: test passes at %.7s and fails at %.7s, the first commit where it fails ([!1](/workspaces/acme/repos/demo/pulls/1) by agent)", f.base, sha)) {
		t.Fatalf("hint from before the repair: %v", found)
	}
	narrow("lint", fail, fail)
	narrow("unit", lost, lost)
	after := hints(ticket)
	if len(after) != 2 || !strings.HasPrefix(after[1].Body, fmt.Sprintf("Hint: lint also fails at %.7s, the last verified commit", f.base)) {
		t.Fatalf("hints after the repair: %v", after)
	}
	if stored := must[*Ticket](t)(read(f.a.Store, func(r *store.Reader) (*Ticket, error) {
		return getRecord[Ticket](r, store.Tickets, itemKey(f.repo.ID, ticket.Number))
	})); !sameJSON(stored, ticket) {
		t.Fatalf("a hint changed the ticket: %v, was %v", stored, ticket)
	}
	f.pass()
	narrow("late", fail, fail)
	if late := hints(ticket); len(late) != 2 {
		t.Fatalf("a closed repair got a hint: %v", late)
	}
}
