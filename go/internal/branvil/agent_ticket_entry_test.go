package branvil_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
)

const agentRepo = branviltest.Repo

func requireAgentResult[T any](t testing.TB, result T, err error) T {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func agentResult[T any](t testing.TB) func(T, error) T {
	t.Helper()
	return func(result T, err error) T {
		t.Helper()
		return requireAgentResult(t, result, err)
	}
}

func agentFixture(t *testing.T) (*branviltest.World, *branvil.Agent, *branvil.Agent) {
	t.Helper()
	w := branviltest.NewWorld(t, nil)
	roster := map[string]string{"rowan": "Rowan Release", "mira": "Mira Review", "new-member": "New Member"}
	return w, w.Service.Agent(branviltest.WS, "rowan", "Rowan", roster), w.Service.Agent(branviltest.WS, "mira", "Mira", roster)
}

func stringPtr(s string) *string { return &s }

func statusReason(t *testing.T, fields base.WorkflowStatusFields) base.WorkflowStatus {
	t.Helper()
	return agentResult[base.WorkflowStatus](t)(base.NewWorkflowStatus(fields))
}

func requireAgentKey(t *testing.T, err error, key string) *base.ServiceError {
	t.Helper()
	var service *base.ServiceError
	if !errors.As(err, &service) || service.Key() != key {
		t.Fatalf("error = %v, want %s", err, key)
	}
	return service
}

func decodeAgent[T any](t *testing.T, value jsontext.Value) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(value, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestAgentTicketWritesKeepAuthorScopeAndWorkTarget(t *testing.T) {
	log := captureServiceLog(t)
	w, agent, _ := agentFixture(t)
	ctx := t.Context()
	create := agentResult[branvil.Written[*branvil.TicketView]](t)
	parent := create(agent.CreateTicket(ctx, agentRepo, branvil.NewTicket{Title: "Parent", Body: "body"})).View
	child := create(agent.CreateTicket(ctx, agentRepo, branvil.NewTicket{
		Title: "Child", Parent: &parent.URL, Assignee: stringPtr("new-member"), Labels: []string{"bug"},
	}))
	if child.View.Author != "rowan" || child.View.Assignee.Name != "new-member" || child.View.Lane != "ready" ||
		child.View.Parent.URL != parent.URL || child.Target.URL != child.View.URL || child.Target.Label != "#"+child.View.Key {
		t.Fatalf("created %#v, target %#v", child.View, child.Target)
	}
	input := branvil.AgentTicketUpdate{Lane: "ready", CurrentTicket: &child.View.URL, Assignee: stringPtr("mira"),
		Patch: branvil.TicketPatch{Title: stringPtr("Should remain Child")}}
	_, err := agent.UpdateTicket(ctx, child.View.URL, input)
	requireAgentKey(t, err, "integrations.branvil.api.ticket_ready_current")
	view := agentResult[*branvil.TicketView](t)(agent.TicketView(ctx, child.View.URL))
	if view.Title != "Child" || view.Assignee.Name != "new-member" {
		t.Fatalf("refused ready move wrote %#v", view)
	}
	w.Want(201, "POST", "/workspaces", w.Owner, map[string]any{"name": "elsewhere"})
	const other = "elsewhere/demo"
	w.Want(201, "POST", "/repos", w.Owner, map[string]any{"path": other})
	foreign := w.Want(201, "POST", "/repos/elsewhere%2Fdemo/tickets", w.Owner, map[string]any{"title": "Foreign"}).S("url")
	if _, err := agent.TicketView(ctx, foreign); err != nil {
		t.Fatal(err)
	}
	for _, err := range []error{
		func() error { _, err := agent.CommentTicket(ctx, foreign, "outside", nil); return err }(),
		func() error {
			_, err := agent.CreateTicket(ctx, agentRepo, branvil.NewTicket{Title: "Cross scoped", Parent: &foreign})
			return err
		}(),
		func() error {
			_, err := agent.UpdateTicket(ctx, child.View.URL, branvil.AgentTicketUpdate{
				Patch: branvil.TicketPatch{AddBlockedBy: []string{foreign}}})
			return err
		}(),
	} {
		if !errors.Is(err, base.ErrServiceOutOfScope) {
			t.Fatalf("cross-scope write = %v", err)
		}
	}
	if strings.Count(log.String(), "out-of-scope write") != 3 {
		t.Error(log.String())
	}
	bad := strings.TrimSuffix(child.View.URL, child.View.Key) + "0" + child.View.Key
	_, err = agent.CommentTicket(ctx, bad, "wrong key", nil)
	requireAgentKey(t, err, "integrations.branvil.api.not_ticket")
	_, err = agent.Read(ctx, branvil.PullRequests, child.View.URL, nil, "")
	requireAgentKey(t, err, "integrations.branvil.api.not_pull_request")
	closed := create(agent.UpdateTicket(ctx, child.View.URL, branvil.AgentTicketUpdate{
		Patch: branvil.TicketPatch{State: stringPtr("closed"), StateReason: base.Maybe[string]{Set: true, Value: stringPtr("completed")}},
	}))
	if !closed.Target.Closed || closed.View.State != "closed" || closed.View.Lane != "done" {
		t.Fatalf("close %#v, target %#v", closed.View, closed.Target)
	}
}

func TestAgentTrackerReadsPaginatesAndRespectsBoardPlacement(t *testing.T) {
	t.Parallel()
	_, a, other := agentFixture(t)
	ctx := t.Context()
	create := func(title string) *branvil.TicketView {
		return agentResult[branvil.Written[*branvil.TicketView]](t)(a.CreateTicket(ctx, agentRepo, branvil.NewTicket{
			Title: title, Lane: stringPtr("ready"),
		})).View
	}
	two, one := create("Second needle"), create("First needle")
	create("An unrelated item")
	agentResult[branvil.Written[*branvil.TicketView]](t)(a.UpdateTicket(ctx, two.URL, branvil.AgentTicketUpdate{Before: one.URL}))
	read := agentResult[branvil.ReadPage](t)
	q := jsontext.Value(`{"lane":"ready","text":"needle","page_size":1}`)
	p := read(a.Read(ctx, branvil.TrackerTickets, agentRepo, q, ""))
	if len(p.Items) != 1 || decodeAgent[branvil.TicketView](t, p.Items[0]).URL != two.URL || p.Continuation == nil {
		t.Fatalf("first ordered page %+v", p)
	}
	p = read(a.Read(ctx, branvil.TrackerTickets, agentRepo, q, *p.Continuation))
	if len(p.Items) != 1 || decodeAgent[branvil.TicketView](t, p.Items[0]).URL != one.URL || p.Continuation != nil {
		t.Fatalf("second ordered page %+v", p)
	}
	author := agentResult[branvil.Written[*branvil.CommentView]](t)(a.CommentTicket(ctx, one.URL, "First  \n", nil))
	reader := agentResult[branvil.Written[*branvil.CommentView]](t)(other.CommentTicket(ctx, one.URL, "Second", nil))
	if author.View.Body != "First" || author.View.Author != "rowan" || reader.View.Author != "mira" || author.Target.URL != one.URL {
		t.Fatalf("comment writes %+v %+v", author, reader)
	}
	p = read(a.Read(ctx, branvil.TicketComments, one.URL, jsontext.Value(`{"page_size":1}`), ""))
	if p.Continuation == nil {
		t.Fatal("first comment page has no continuation")
	}
	_, err := other.Read(ctx, branvil.TicketComments, one.URL, nil, *p.Continuation)
	if !errors.Is(err, base.ErrServiceInvalidContinuation) {
		t.Fatalf("borrowed cursor = %v", err)
	}
	for _, invalid := range []jsontext.Value{
		[]byte("[]"), []byte(`{"page_size":0}`), []byte(`{"page_size":101}`),
		[]byte(`{"path":"/repos"}`), []byte(`{"lane":"unknown"}`), []byte(`{"state":4}`),
	} {
		_, err := a.Read(ctx, branvil.TrackerTickets, agentRepo, invalid, "")
		if !errors.Is(err, base.ErrServiceInvalidParameters) {
			t.Errorf("%s: %v", invalid, err)
		}
	}
	p = read(a.Read(ctx, branvil.Tickets, one.URL, nil, ""))
	if p.Target == nil || p.Target.Label != "#"+one.Key || len(p.Items) != 1 {
		t.Fatalf("ticket read %+v", p)
	}
	reaction := agentResult[*branvil.ReactionAdded](t)(other.ReactTicket(ctx, one.URL, author.View.ID, base.ReactionAck))
	if reaction.Reaction != "ack" || reaction.ID != author.View.ID {
		t.Fatalf("reaction %+v", reaction)
	}
}

func TestAgentTicketPatrolOrdersWorkAndRereadsTheBoard(t *testing.T) {
	t.Parallel()
	w, a, other := agentFixture(t)
	ctx := t.Context()
	create := func(title, lane string, assignee *string, edit func(*branvil.NewTicket)) *branvil.TicketView {
		input := branvil.NewTicket{Title: title, Lane: &lane, Assignee: assignee}
		if edit != nil {
			edit(&input)
		}
		return agentResult[branvil.Written[*branvil.TicketView]](t)(other.CreateTicket(ctx, agentRepo, input)).View
	}
	mine := stringPtr("rowan")
	ready := create("Ready", "ready", mine, nil)
	working := create("Working", "in_progress", mine, nil)
	otherOwner := create("Other assignee", "ready", stringPtr("mira"), nil)
	newLane := create("New", "new", mine, nil)
	closed := create("Closed", "in_progress", mine, nil)
	update := agentResult[branvil.Written[*branvil.TicketView]](t)
	update(a.UpdateTicket(ctx, closed.URL, branvil.AgentTicketUpdate{Patch: branvil.TicketPatch{State: stringPtr("closed")}}))
	parent := create("Interactive", "ready", mine, func(t *branvil.NewTicket) { t.Interactive = true })
	create("Interactive child", "ready", mine, func(t *branvil.NewTicket) { t.Parent = &parent.URL })
	create("Interactive child at work", "in_progress", mine, func(t *branvil.NewTicket) { t.Parent = &parent.URL })
	create("Other assignee at work", "in_progress", stringPtr("mira"), nil)
	create("Unassigned at work", "in_progress", nil, nil)
	blocked := create("Blocked ticket", "ready", mine, func(t *branvil.NewTicket) { t.BlockedBy = []string{ready.URL} })
	mention := create("Mention", "new", stringPtr("mira"), func(t *branvil.NewTicket) { t.Body = "ask @rowan" })
	comment := agentResult[branvil.Written[*branvil.CommentView]](t)(other.CommentTicket(ctx, mention.URL, "again @rowan", nil))
	empty := branvil.NewRunHistory(nil)
	list := agentResult[[]branvil.Task](t)
	tasks := list(a.TicketCandidates(ctx, empty))
	if len(tasks) != 3 || tasks[0].URL != working.URL || tasks[1].URL != ready.URL || tasks[2].URL != mention.URL {
		t.Fatalf("candidates %+v", tasks)
	}
	refresh := agentResult[*branvil.Task](t)
	for _, ignored := range []*branvil.TicketView{otherOwner, newLane, closed} {
		if got := refresh(a.RefreshTicket(ctx, ignored.URL, empty)); got != nil {
			t.Errorf("refresh selected %q: %+v", ignored.Title, got)
		}
	}
	if tasks[2].Assignee != nil || tasks[2].TriggerReason != "issue_mention" ||
		tasks[2].Comments[0].Author != "Mira Review" || tasks[2].MentionAt == nil {
		t.Fatalf("mention candidate %+v", tasks[2])
	}
	count := agentResult[int](t)(a.InProgressTicketCount(ctx))
	if count != 3 {
		t.Fatalf("in progress = %d", count)
	}
	_, err := a.MoveTicket(ctx, blocked.URL, "in_progress")
	requireAgentKey(t, err, "integrations.branvil.api.refused")
	commentPath := fmt.Sprintf("%s/tickets/%s/comments/%s", w.RepoPath(), mention.Key, comment.View.ID)
	w.Want(200, "PATCH", commentPath, w.Mira, map[string]any{"body": "mention edited away"})
	agentResult[branvil.Written[*branvil.TicketView]](t)(other.UpdateTicket(ctx, mention.URL,
		branvil.AgentTicketUpdate{Patch: branvil.TicketPatch{Body: stringPtr("ordinary body")}}))
	if got := refresh(a.RefreshTicket(ctx, mention.URL, empty)); got != nil {
		t.Fatalf("edited mention still selected %+v", got)
	}
	w.Want(200, "PATCH", commentPath, w.Mira, map[string]any{"body": "again @rowan"})
	if got := refresh(a.RefreshTicket(ctx, mention.URL, empty)); got == nil || got.TriggerReason != "issue_mention" {
		t.Fatalf("restored mention was not selected %+v", got)
	}
	w.Want(204, "DELETE", commentPath, w.Mira, nil)
	if got := refresh(a.RefreshTicket(ctx, mention.URL, empty)); got != nil {
		t.Fatalf("deleted mention still selected %+v", got)
	}
	if !agentResult[bool](t)(a.MoveTicket(ctx, ready.URL, "in_progress")) {
		t.Fatal("ready ticket did not move")
	}
	read := agentResult[*branvil.TicketView](t)(a.TicketView(ctx, ready.URL))
	if read.Lane != "in_progress" || read.Assignee.Name != "rowan" {
		t.Fatalf("moved ticket %+v", read)
	}
}

func TestAgentTicketPatrolUsesRecordedRunsAndIgnoresStatusNotices(t *testing.T) {
	t.Parallel()
	_, a, other := agentFixture(t)
	ctx := t.Context()
	ticket := agentResult[branvil.Written[*branvil.TicketView]](t)(a.CreateTicket(ctx, agentRepo, branvil.NewTicket{
		Title: "Working", Lane: stringPtr("in_progress"), Assignee: stringPtr("rowan"),
	})).View
	status := statusReason(t, base.WorkflowStatusFields{Reason: base.ReasonFailed, PersonID: "rowan"})
	notice := agentResult[branvil.Written[*branvil.CommentView]](t)(other.CommentTicket(ctx, ticket.URL, "@rowan failure", &status))
	at := agentResult[time.Time](t)(time.Parse(time.RFC3339Nano, notice.View.CreatedAt)).Add(time.Millisecond)
	run := branvil.RecordedRun{URL: ticket.URL, StartedAt: &at,
		States: []branvil.RecordedState{{URL: ticket.URL, Status: status}}}
	refresh := agentResult[*branvil.Task](t)
	if task := refresh(a.RefreshTicket(ctx, ticket.URL, branvil.NewRunHistory([]branvil.RecordedRun{run}))); task != nil {
		t.Fatalf("failed run reopened by notice %+v", task)
	}
	if task := refresh(a.RefreshTicket(ctx, ticket.URL, branvil.RunHistory{})); task == nil || task.TriggerReason != "working_lane" {
		t.Fatalf("without recorded hold %+v", task)
	}
	before := agentResult[time.Time](t)(time.Parse(time.RFC3339Nano, ticket.Assignee.AssignedAt)).Add(-time.Second)
	run.StartedAt = &before
	if task := refresh(a.RefreshTicket(ctx, ticket.URL, branvil.NewRunHistory([]branvil.RecordedRun{run}))); task == nil || task.TriggerReason != "working_lane" {
		t.Fatalf("a hold before assignment blocked work: %+v", task)
	}
	comment := agentResult[branvil.Written[*branvil.CommentView]](t)(other.CommentTicket(ctx, ticket.URL, "ordinary comment", nil))
	commentAt := agentResult[time.Time](t)(time.Parse(time.RFC3339Nano, comment.View.CreatedAt))
	assignedAt := agentResult[time.Time](t)(time.Parse(time.RFC3339Nano, ticket.Assignee.AssignedAt))
	// Preserve the assignment boundary while putting the earlier run before the comment.
	run.StartedAt = &assignedAt
	if !commentAt.After(assignedAt) {
		t.Fatal("comment does not follow assignment")
	}
	if task := refresh(a.RefreshTicket(ctx, ticket.URL, branvil.NewRunHistory([]branvil.RecordedRun{run}))); task == nil || task.TriggerReason != "issue_comment" {
		t.Fatalf("new ordinary comment %+v", task)
	}
}

func TestAgentTicketAttachmentsAreLimitedAndTiedToTheirTicket(t *testing.T) {
	t.Parallel()
	_, a, _ := agentFixture(t)
	ctx := t.Context()
	data := []byte("a,b\n1,2\n")
	at := agentResult[*branvil.AttachmentView](t)(a.UploadAttachment(ctx, agentRepo, stringPtr("一覧 1.csv"), data))
	create := agentResult[branvil.Written[*branvil.TicketView]](t)
	one := create(a.CreateTicket(ctx, agentRepo, branvil.NewTicket{Title: "One", Body: "[notes](" + at.URL + ")"})).View
	two := create(a.CreateTicket(ctx, agentRepo, branvil.NewTicket{Title: "Two"})).View
	dl := agentResult[branvil.Download[branvil.AgentAttachment]](t)(a.Attachment(ctx, one.URL, at.ID, len(data)))
	if !slices.Equal(dl.Content, data) || dl.Metadata.Name != "一覧 1.csv" || !reflect.DeepEqual(dl.Metadata.ReferencedBy, []string{"body"}) {
		t.Fatalf("download %+v", dl)
	}
	_, err := a.Attachment(ctx, one.URL, at.ID, len(data)-1)
	requireAgentKey(t, err, "integrations.resources.attachment_too_large")
	_, err = a.Attachment(ctx, two.URL, at.ID, len(data))
	requireAgentKey(t, err, "integrations.resources.attachment_missing")
}

func TestAgentPullAttachmentsAreLimitedToThoseItsBodyRefersTo(t *testing.T) {
	t.Parallel()
	w, a, reviewer := agentFixture(t)
	ctx := t.Context()
	// One of the pull request's repository, and one of another repository of
	// its workspace.
	w.Want(201, "POST", "/repos", w.Owner, map[string]any{"path": "acme/other"})
	// Another workspace's files stay out of reach, whatever the body says.
	w.Want(201, "POST", "/workspaces", w.Owner, map[string]any{"name": "elsewhere"})
	w.Want(201, "POST", "/repos", w.Owner, map[string]any{"path": "elsewhere/demo"})
	data := pngOf(16)
	upload := agentResult[*branvil.AttachmentView](t)
	own := upload(a.UploadAttachment(ctx, agentRepo, stringPtr("own.png"), data))
	near := upload(a.UploadAttachment(ctx, "acme/other", stringPtr("near.png"), data))
	unrelated := upload(a.UploadAttachment(ctx, agentRepo, stringPtr("unrelated.png"), data))
	foreign := sendRaw(t, w.Server, "POST", branvil.APIPrefix+"/repos/elsewhere%2Fdemo/attachments", w.Owner, nil, data).json()
	w.PushChange("feature", "README.md", "changed\n")
	p := agentResult[branvil.AgentPullCreated](t)(a.CreatePull(ctx, agentRepo, branvil.NewPull{
		Head: "feature", Title: "Change", Body: own.URL + " " + near.URL + " " + foreign.S("url")})).View
	page := agentResult[branvil.ReadPage](t)(reviewer.Read(ctx, branvil.PullRequestAttachments, p.URL, nil, ""))
	if len(page.Items) != 2 {
		t.Fatalf("listed %s", page.Items)
	}
	for i, want := range []*branvil.AttachmentView{own, near} {
		if listed := decodeAgent[branvil.ReferencedAttachment](t, page.Items[i]); listed.AttachmentView != *want {
			t.Errorf("listed %+v, not %+v", listed, want)
		}
		dl := agentResult[branvil.Download[branvil.AgentAttachment]](t)(reviewer.PullAttachment(ctx, p.URL, want.ID, len(data)))
		if !slices.Equal(dl.Content, data) || dl.Metadata.Name != want.Name {
			t.Errorf("download %+v", dl)
		}
	}
	_, err := reviewer.PullAttachment(ctx, p.URL, own.ID, len(data)-1)
	requireAgentKey(t, err, "integrations.resources.attachment_too_large")
	for _, id := range []string{unrelated.ID, foreign.S("id")} {
		_, err = reviewer.PullAttachment(ctx, p.URL, id, len(data))
		requireAgentKey(t, err, "integrations.resources.attachment_missing")
	}
}

func TestPatrolFaultsRecordCancellationAndUnavailableWithoutWriting(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		faults := &branviltest.Faults{}
		url := "https://example.invalid/tickets/1"
		faults.Fail("in_progress_ticket_count", base.ErrServiceUnavailable)
		if _, err := faults.InProgressTicketCount(ctx); !errors.Is(err, base.ErrServiceUnavailable) {
			t.Fatalf("count error %v", err)
		}
		arrived := faults.Block("move_ticket")
		done := make(chan error, 1)
		go func() { _, err := faults.MoveTicket(ctx, url, "in_progress"); done <- err }()
		if call := <-arrived; call.Subject != url {
			t.Fatalf("blocked call %+v", call)
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("blocked call error %v", err)
		}
		if got := faults.Calls(); len(got) != 2 || got[1].Operation != "move_ticket" {
			t.Fatalf("calls %+v", got)
		}
	})
}

func TestInProcessAgentCannotUseOwnerOrRunnerIdentity(t *testing.T) {
	t.Parallel()
	w, agent, _ := agentFixture(t)
	ctx := t.Context()
	ticket := w.Ticket("Target")
	for _, name := range []string{"alice", "runner-1"} {
		if name != "alice" {
			w.Member(w.Owner, name, "runner")
		}
		fake := w.Service.Agent(branviltest.WS, name, "", nil)
		_, err := fake.CommentTicket(ctx, ticket.S("url"), "wrong identity", nil)
		requireAgentKey(t, err, "integrations.branvil.api.refused")
	}
	w.Stop()
	_, err := agent.TicketView(ctx, ticket.S("url"))
	failure := requireAgentKey(t, err, "integrations.branvil.api.stopped")
	if !failure.IsUnavailable() {
		t.Fatal("stopped service received the read")
	}
}

func TestAgentGitCredentialLivesForOneRunAndOwnerRotationIsPerDevice(t *testing.T) {
	t.Parallel()
	w, a, _ := agentFixture(t)
	ctx := t.Context()
	cred := agentResult[base.GitCredential](t)
	first, second := cred(a.GitCredential(ctx)), cred(a.GitCredential(ctx))
	if first.Username() != "rowan" || first.Password() != second.Password() {
		t.Fatal("run did not reuse its member credential")
	}
	member := func(c base.GitCredential, want int) { w.Want(want, "GET", "/members/"+c.Username(), c.Password(), nil) }
	member(first, http.StatusOK)
	a.Close()
	member(first, http.StatusUnauthorized)
	owner := agentResult[*base.GitCredential](t)
	a1 := owner(w.Service.OwnerGitCredential(w.URL, "019691c2-8dc0-7654-8000-0000abc01234", "First"))
	b := owner(w.Service.OwnerGitCredential(w.URL, "019691c2-8dc0-7654-8000-0000deadbeef", "Second"))
	a2 := owner(w.Service.OwnerGitCredential(w.URL, "019691c2-8dc0-7654-8000-0000abc01234", "Renamed"))
	fetch := func(c *base.GitCredential, want int) {
		req, err := http.NewRequestWithContext(ctx, "GET", w.URL+"/git/acme/demo.git/info/refs?service=git-upload-pack", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.SetBasicAuth(c.Username(), c.Password())
		if status, _ := w.Do(req); status != want {
			t.Fatalf("fetch status %d want %d", status, want)
		}
	}
	fetch(a1, http.StatusUnauthorized)
	member(*a2, http.StatusUnauthorized)
	fetch(b, http.StatusOK)
	fetch(a2, http.StatusOK)
	dir := t.TempDir()
	git := func(args ...string) error {
		_, err := branviltest.GitHTTP(t, dir, a2.Username(), a2.Password(), args...)
		return err
	}
	if err := git("clone", "-q", w.URL+"/git/acme/demo.git", "."); err != nil {
		t.Fatal(err)
	}
	if err := git("fetch", "origin", "main"); err != nil {
		t.Fatal(err)
	}
	if err := git("push", "origin", "HEAD:refs/heads/device-write"); err == nil {
		t.Fatal("device pushed")
	}
	for _, endpoint := range []struct{ method, path string }{{"GET", "info/refs?service=git-receive-pack"}, {"POST", "git-receive-pack"}} {
		req, err := http.NewRequestWithContext(ctx, endpoint.method, w.URL+"/git/acme/demo.git/"+endpoint.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.SetBasicAuth(a2.Username(), a2.Password())
		if status, _ := w.Do(req); status != http.StatusForbidden {
			t.Fatalf("push status %d", status)
		}
	}
	if other := owner(w.Service.OwnerGitCredential("http://127.0.0.1:1", "019691c2-8dc0-7654-8000-0000abc01234", "First")); other != nil {
		t.Fatal("foreign origin received owner credential")
	}
	left := cred(a.GitCredential(ctx))
	w.Restart()
	member(left, http.StatusUnauthorized)
	fetch(b, http.StatusOK)
}

func TestAgentTicketPatrolFiltersMentionsAndRetainsAssignmentEvidence(t *testing.T) {
	t.Parallel()
	_, a, b := agentFixture(t)
	ctx := t.Context()
	create := agentResult[branvil.Written[*branvil.TicketView]](t)
	ticket := create(a.CreateTicket(ctx, agentRepo, branvil.NewTicket{Title: "Own mention", Body: "@rowan please", Assignee: stringPtr("mira")})).View
	get := agentResult[*branvil.Task](t)
	history := branvil.RunHistory{}
	if task := get(a.RefreshTicket(ctx, ticket.URL, history)); task != nil {
		t.Fatalf("ticket author mentioned themselves %+v", task)
	}

	comment := agentResult[branvil.Written[*branvil.CommentView]](t)
	comment(b.CommentTicket(ctx, ticket.URL, "@rowan please", nil))
	if task := get(a.ReceiveTicketCandidate(ctx, ticket.URL, history)); task == nil || task.TriggerReason != "issue_mention" {
		t.Fatalf("another person's mention %+v", task)
	}
	notice := statusReason(t, base.WorkflowStatusFields{Reason: base.ReasonNotice, PersonID: "rowan"})
	comment(a.CommentTicket(ctx, ticket.URL, "notice", &notice))
	if task := get(a.ReceiveTicketCandidate(ctx, ticket.URL, history)); task == nil {
		t.Fatal("workflow notice consumed a mention")
	}
	comment(a.CommentTicket(ctx, ticket.URL, "answered", nil))
	if task := get(a.ReceiveTicketCandidate(ctx, ticket.URL, history)); task != nil {
		t.Fatalf("ordinary reply did not clear mention %+v", task)
	}
	if task := get(a.RefreshTicket(ctx, ticket.URL, history)); task == nil {
		t.Fatal("patrol used the reply as a run result")
	}

	working := create(a.CreateTicket(ctx, agentRepo, branvil.NewTicket{Title: "Working", Assignee: stringPtr("rowan"), Lane: stringPtr("in_progress")})).View
	result := comment(b.CommentTicket(ctx, working.URL, "@new-member only for you", nil))
	at := agentResult[time.Time](t)(time.Parse(time.RFC3339Nano, result.View.CreatedAt))
	run := branvil.RecordedRun{URL: working.URL, StartedAt: &at, Completed: true}
	after := branvil.NewRunHistory([]branvil.RecordedRun{run})
	if task := get(a.RefreshTicket(ctx, working.URL, after)); task != nil {
		t.Fatalf("comment for another member called assignee %+v", task)
	}
	for !time.Now().Truncate(time.Millisecond).After(at) {
		time.Sleep(time.Millisecond)
	}
	comment(b.CommentTicket(ctx, working.URL, "latest comment", nil))
	task := get(a.RefreshTicket(ctx, working.URL, after))
	if task == nil || task.TriggerReason != "issue_comment" || len(task.Comments) != 2 || task.Comments[0].Content != "@new-member only for you" {
		t.Fatalf("selection lost the original conversation %+v", task)
	}
}

func TestAgentLinksCloseTheirTicketAndUnblockTheBoard(t *testing.T) {
	t.Parallel()
	w, a, b := agentFixture(t)
	ctx := t.Context()
	create := agentResult[branvil.Written[*branvil.TicketView]](t)
	one := create(a.CreateTicket(ctx, agentRepo, branvil.NewTicket{Title: "First"})).View
	two := create(a.CreateTicket(ctx, agentRepo, branvil.NewTicket{Title: "Follow-on", BlockedBy: []string{one.URL}, Assignee: stringPtr("mira")})).View
	candidates := agentResult[[]branvil.Task](t)
	if got := candidates(b.TicketCandidates(ctx, branvil.RunHistory{})); len(got) != 0 {
		t.Fatalf("blocked ticket selected %+v", got)
	}
	w.PushChange("task", "f.txt", "a\n")
	p := agentResult[branvil.AgentPullCreated](t)(a.CreatePull(ctx, agentRepo, branvil.NewPull{
		Head: "task", Title: "First", Tickets: []branvil.LinkInput{{URL: one.URL, Closes: true}},
	})).View
	page := agentResult[branvil.ReadPage](t)(a.Read(ctx, branvil.TicketPullRequests, one.URL, nil, ""))
	if len(page.Items) != 1 || decodeAgent[branvil.LinkedPull](t, page.Items[0]).URL != p.URL {
		t.Fatalf("ticket links %+v", page)
	}
	w.Want(http.StatusOK, "POST", w.PullPath(p.Number)+"/merge", w.Owner, map[string]any{"expected_head": p.HeadSHA, "expected_base": p.BaseSHA})
	view := agentResult[*branvil.TicketView](t)(a.TicketView(ctx, one.URL))
	if view.State != "closed" {
		t.Fatalf("merge did not close ticket %+v", view)
	}
	if got := candidates(b.TicketCandidates(ctx, branvil.RunHistory{})); len(got) != 1 || got[0].URL != two.URL || got[0].TriggerReason != "ready_lane" {
		t.Fatalf("after merge candidates %+v", got)
	}
}

func TestAgentTicketPatrolFiltersCommentsBeforeAssignment(t *testing.T) {
	t.Parallel()
	_, a, b := agentFixture(t)
	ctx := t.Context()
	write := agentResult[branvil.Written[*branvil.TicketView]](t)
	p := write(a.CreateTicket(ctx, agentRepo, branvil.NewTicket{Title: "Assignment", Lane: stringPtr("in_progress")})).View
	comment := agentResult[branvil.Written[*branvil.CommentView]](t)
	old := comment(b.CommentTicket(ctx, p.URL, "@rowan Before assignment", nil)).View
	at := agentResult[time.Time](t)(time.Parse(time.RFC3339Nano, old.CreatedAt))
	waitPastAgentTimestamp(at)
	assigned := write(a.UpdateTicket(ctx, p.URL, branvil.AgentTicketUpdate{Assignee: stringPtr("rowan")})).View
	assignedAt := agentResult[time.Time](t)(time.Parse(time.RFC3339Nano, assigned.Assignee.AssignedAt))
	history := branvil.RunHistory{}
	refresh := agentResult[*branvil.Task](t)
	list := agentResult[[]branvil.Task](t)
	assertTask := func(reason string, wantComments int) {
		t.Helper()
		all := list(a.TicketCandidates(ctx, history))
		refreshed := refresh(a.RefreshTicket(ctx, p.URL, history))
		if len(all) != 1 || refreshed == nil || !reflect.DeepEqual(all[0], *refreshed) {
			t.Fatalf("candidate %+v and refresh %+v disagree", all, refreshed)
		}
		if refreshed.TriggerReason != reason || len(refreshed.Comments) != wantComments || refreshed.Comments[0].Content != old.Body {
			t.Fatalf("expected %s with %d visible comments, got %+v", reason, wantComments, refreshed)
		}
	}
	assertTask("working_lane", 1)
	waitPastAgentTimestamp(assignedAt)
	comment(b.CommentTicket(ctx, p.URL, "After assignment", nil))
	assertTask("issue_comment", 2)
}

func TestAgentTicketRelationsReadBothDirectionsAndRemoveLinks(t *testing.T) {
	t.Parallel()
	_, a, _ := agentFixture(t)
	ctx := t.Context()
	write := agentResult[branvil.Written[*branvil.TicketView]](t)
	create := func(title string) string {
		return write(a.CreateTicket(ctx, agentRepo, branvil.NewTicket{Title: title})).View.URL
	}
	parent, blocker, child := create("Parent"), create("Blocker"), create("Child")
	patch := func(parent string, add, remove []string) {
		write(a.UpdateTicket(ctx, child, branvil.AgentTicketUpdate{Patch: branvil.TicketPatch{
			Parent: base.Maybe[string]{Set: true, Value: &parent}, AddBlockedBy: add, RemoveBlockedBy: remove,
		}}))
	}
	read := agentResult[branvil.ReadPage](t)
	view := func(url string) branvil.TicketView {
		return decodeAgent[branvil.TicketView](t, read(a.Read(ctx, branvil.Tickets, url, nil, "")).Items[0])
	}
	patch(parent, []string{blocker}, nil)
	p, b, c := view(parent), view(blocker), view(child)
	if len(p.Children) != 1 || p.Children[0].URL != child || len(b.Blocks) != 1 || b.Blocks[0].URL != child ||
		c.Parent == nil || c.Parent.URL != parent || len(c.BlockedBy) != 1 || c.BlockedBy[0].URL != blocker {
		t.Fatalf("child links not read in both directions: %+v %+v %+v", p, b, c)
	}
	patch("", nil, []string{blocker})
	p, b, c = view(parent), view(blocker), view(child)
	if len(p.Children) != 0 || len(b.Blocks) != 0 || c.Parent != nil || len(c.BlockedBy) != 0 {
		t.Fatalf("cleared parent and blocker still present: %+v %+v %+v", p, b, c)
	}
}

func TestAgentTrackerSearchExcludesPullTitleMatch(t *testing.T) {
	t.Parallel()
	w, a, _ := agentFixture(t)
	ctx := t.Context()
	const title = "Contractneedle-PR-only-match"
	w.PushChange("ticket-search-decoy", "feature.txt", "feature\n")
	p := agentResult[branvil.AgentPullCreated](t)(a.CreatePull(ctx, agentRepo, branvil.NewPull{Head: "ticket-search-decoy", Title: title}))
	if p.Target.Title != title {
		t.Fatalf("decoy PR title %q", p.Target.Title)
	}
	page := agentResult[branvil.ReadPage](t)(a.Read(ctx, branvil.TrackerTickets, agentRepo, jsontext.Value(`{"text":"Contractneedle-PR-only-match","state":"all"}`), ""))
	if len(page.Items) != 0 {
		t.Fatalf("PR title matched a ticket search: %+v", page)
	}
}

func TestAgentRevocation(t *testing.T) {
	log := captureServiceLog(t)
	w, a, _ := agentFixture(t)
	if _, err := a.GitCredential(t.Context()); err != nil {
		t.Fatal(err)
	}
	w.Stop()
	a.Close()
	if !strings.Contains(log.String(), "stopped") {
		t.Error(log.String())
	}
}

func TestFailedRepairResumesButRateLimitStillHolds(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	ticket := w.SeedRepair("rowan")
	a := w.Service.Agent(branviltest.WS, "rowan", "Rowan", nil)
	ctx := t.Context()
	if !agentResult[bool](t)(a.MoveTicket(ctx, ticket.S("url"), "in_progress")) {
		t.Fatal("repair did not move")
	}
	at := time.Now()
	refresh := func(fields base.WorkflowStatusFields) *branvil.Task {
		t.Helper()
		fields.PersonID = "rowan"
		url := ticket.S("url")
		run := branvil.RecordedRun{URL: url, StartedAt: &at, States: []branvil.RecordedState{{URL: url, Status: statusReason(t, fields)}}}
		return agentResult[*branvil.Task](t)(a.RefreshTicket(ctx, url, branvil.NewRunHistory([]branvil.RecordedRun{run})))
	}
	if task := refresh(base.WorkflowStatusFields{Reason: base.ReasonFailed}); task == nil || task.TriggerReason != "working_lane" {
		t.Fatalf("failed repair: %+v", task)
	}
	if task := refresh(base.WorkflowStatusFields{Reason: base.ReasonRateLimited, RetryAfterAt: at.Add(time.Hour).Format(time.RFC3339Nano)}); task != nil {
		t.Fatalf("rate-limited repair: %+v", task)
	}
}
