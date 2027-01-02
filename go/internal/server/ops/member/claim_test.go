package member

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/environment/host"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/ops/execution"
	"guildbotics/go/internal/server/runhistory"
	"guildbotics/go/internal/wire"
)

func (e *gitEntry) uncheckedChat() *host.Invocation {
	e.s.Boundary = new(execution.Boundary)
	inv := &host.Invocation{PersonID: "alex", RunID: "chat-run", WorkKind: "chat", WorkIdentity: "thread", Cwd: e.clones, ChatSubject: &wire.ChatSubject{Service: "local", ChannelID: "general", ThreadID: "thread", EventID: "original", SelfUserID: "local-alex"}}
	startChatBatch(e.t, e.s, *inv)
	return inv
}

func (e *gitEntry) chat() *host.Invocation {
	inv := e.uncheckedChat()
	responseObject(e.t, e.operation(inv, "", "chat", "updates"))
	return inv
}

func (e *gitEntry) operation(inv *host.Invocation, body string, args ...string) protocol.MemberResult {
	e.t.Helper()
	args = append(args, "--person", "alex", "--format", "json")
	if body != "" {
		args = append(args, "--content-stdin")
	}
	return e.s.Execute(e.t.Context(), protocol.MemberRequest{Arguments: args, Stdin: body}, false, nil, inv).Result
}

func (e *gitEntry) assigned(title string) string {
	alex := "alex"
	result, err := e.agent().CreateTicket(e.t.Context(), gitRepo, branvil.NewTicket{Title: title, Assignee: &alex})
	if err != nil {
		e.t.Fatal(err)
	}
	return result.Target.URL
}

func TestChatClaimsTwoTicketsAndRejectsConcurrentWrites(t *testing.T) {
	e := newGitEntry(t)
	inv := e.chat()
	one, two := e.assigned("one"), e.assigned("two")
	manual := &host.Invocation{PersonID: "alex", RunID: "ask-run", WorkKind: "command", WorkIdentity: "ask"}
	update := func(i *host.Invocation, url, title string) protocol.MemberResult {
		return e.operation(i, "", "ticket", "update", "--url", url, "--title", title)
	}
	for _, url := range []string{one, two} {
		responseObject(t, update(inv, url, "chat"))
		if !e.s.Boundary.HasWork(execution.Item(e.s.Workspace, "alex", "ticket", url)) {
			t.Fatal(url)
		}
		for _, i := range []*host.Invocation{nil, manual} {
			if r := update(i, url, "wrong"); r.ExitCode == 0 || !strings.Contains(r.Stderr, url) {
				t.Fatal(r)
			}
		}
		view, err := e.agent().TicketView(t.Context(), url)
		if err != nil || view.Title != "chat" {
			t.Fatal(view, err)
		}
	}
	e.s.Boundary.Release(inv.RunID)
	responseObject(t, update(nil, one, "outside"))
	responseObject(t, update(manual, one, "manual"))
	if r := update(inv, one, "wrong"); r.ExitCode == 0 {
		t.Fatal(r)
	}
}

func TestChatPullKeepsCheckoutAndWaitAfterRelease(t *testing.T) {
	e := newGitEntry(t)
	e.commitMain(".guildbotics-ci.toml", pipeline(true))
	e.branch("topic", "file", "change")
	inv := e.chat()
	processes, stop := e.vm.serve(t)
	defer stop()
	prepare := func(i host.Invocation, args ...string) string {
		result := e.s.Guest(t.Context(), append([]string{"git", "prepare", "--person", "alex"}, args...), "", i, processes)
		return okGit(t, result)["repo_path"].(string)
	}
	path := prepare(*inv, "--repo", gitRepo, "--branch", "topic")
	stage(t, path, "pending")
	pr := responseObject(t, e.operation(inv, "body", "pr", "create", "--repo", gitRepo, "--head", "topic", "--title", "original"))
	url := pr["url"].(string)
	responseObject(t, e.operation(inv, "waiting", "checks", "await"))
	e.s.Boundary.Release(inv.RunID)
	for _, i := range []*host.Invocation{nil, {PersonID: "alex", RunID: "other", WorkKind: "chat", WorkIdentity: "second"}} {
		if r := e.operation(i, "", "pr", "update", "--url", url, "--title", "wrong"); r.ExitCode == 0 || !strings.Contains(r.Stderr, url) {
			t.Fatal(r)
		}
	}
	view, err := e.agent().PullView(t.Context(), url)
	if err != nil || view.Title != "original" {
		t.Fatal(view, err)
	}
	records, err := observability.OpenRunStore(e.s.Workspace).MemberRecords("alex")
	if err != nil {
		t.Fatal(err)
	}
	gitIn(t, e.seed, "checkout", "-q", "topic")
	gitIn(t, e.seed, "commit", "--allow-empty", "-qm", "next")
	gitIn(t, e.seed, "push", "-q", "origin", "topic")
	task, err := e.agent().RefreshPullRequest(t.Context(), url, runhistory.Read("alex", records))
	if err != nil || task == nil || task.Resumes == nil || task.Resumes.WorkIdentity != url || task.Resumes.WorkKind != "pull_request" {
		t.Fatal(task, err)
	}
	resumed := host.Invocation{PersonID: "alex", WorkKind: task.Resumes.WorkKind, WorkIdentity: task.Resumes.WorkIdentity, Cwd: e.clones}
	if got := prepare(resumed, "--pr-url", url); got != path || gitIn(t, path, "status", "--porcelain") == "" {
		t.Fatal(got, path)
	}
}

func TestChatMentionCompletionAndOwnership(t *testing.T) {
	e := newGitEntry(t)
	inv := e.chat()
	agent := e.agent()
	if _, err := agent.DefaultBranch(t.Context(), gitRepo); err != nil {
		t.Fatal(err)
	}
	other := e.s.Branvil.Agent("acme", "ben", "Ben", nil)
	defer other.Close()
	ticket, err := other.CreateTicket(t.Context(), gitRepo, branvil.NewTicket{Title: "question", Assignee: new("ben"), Body: "@alex please check"})
	if err != nil {
		t.Fatal(err)
	}
	url := ticket.Target.URL
	task, err := agent.RefreshTicket(t.Context(), url, branvil.RunHistory{})
	if err != nil || task == nil || task.MentionAt == nil {
		t.Fatal(task, err)
	}
	if r := e.operation(inv, "", "ticket", "update", "--url", url, "--title", "wrong"); r.ExitCode == 0 {
		t.Fatal(r)
	}
	responseObject(t, e.operation(inv, "answer", "ticket", "comment", "--url", url))
	records, err := observability.OpenRunStore(e.s.Workspace).MemberRecords("alex")
	if err != nil || !runhistory.Mentions("alex", records).Processed(task) {
		t.Fatal(err, task)
	}
}

func TestChatRejectsUnreadableWorkBeforeCreatingPull(t *testing.T) {
	e := newGitEntry(t)
	inv := e.chat()
	e.branch("change", "file", "body")
	one, two := e.assigned("first"), e.assigned("second")
	if r := e.operation(inv, "body", "pr", "create", "--repo", gitRepo, "--head", "change", "--title", "change", "--issue-url", one, "--issue-url", two, "--issue-url", one+"9999"); r.ExitCode == 0 {
		t.Fatal(r)
	}
	if urls, err := e.agent().OpenPullRequests(t.Context(), gitRepo, "change"); err != nil || len(urls) != 0 {
		t.Fatal(urls, err)
	}
	pr := responseObject(t, e.operation(inv, "body", "pr", "create", "--repo", gitRepo, "--head", "change", "--title", "change", "--issue-url", one))
	if r := e.operation(nil, "", "ticket", "update", "--url", one, "--title", "wrong"); r.ExitCode == 0 {
		t.Fatal(r)
	}
	url := pr["url"].(string)
	responseObject(t, e.operation(inv, "", "pr", "update", "--url", url, "--issue-url", one, "--issue-url", two))
	if !e.s.Boundary.Owns(inv.RunID, execution.Item(e.s.Workspace, "alex", "pull_request", url)) {
		t.Fatal("updated pull was not reserved")
	}
}

func TestChatClaimsPullWithTwoAssignedTickets(t *testing.T) {
	e := newGitEntry(t)
	inv := e.chat()
	head := e.branch("change", "file", "body")
	one, two := e.assigned("first"), e.assigned("second")
	pr := responseObject(t, e.operation(inv, "body", "pr", "create", "--repo", gitRepo, "--head", "change", "--title", "change", "--issue-url", one, "--issue-url", two))
	url := pr["url"].(string)
	key := execution.Item(e.s.Workspace, "alex", "pull_request", url)
	links, err := e.agent().LinkedTickets(t.Context(), url)
	if err != nil || len(links) != 2 || !e.s.Boundary.Owns(inv.RunID, key) {
		t.Fatal(links, err)
	}
	responseObject(t, e.operation(inv, "", "pr", "update", "--url", url, "--title", "updated"))
	other := e.s.Branvil.Agent("acme", "ben", "Ben", nil)
	defer other.Close()
	comment, err := other.ReviewComment(t.Context(), url, branvil.NewInline{Body: "question", Commit: head, Path: "file", Side: "RIGHT", Line: 1})
	if err != nil {
		t.Fatal(err)
	}
	readProcedure(t, e.s, inv, handling)
	wantProcedures(t, e.operation(inv, "answer", "pr", "reply", "--url", url, "--reply-target-id", comment.View.ID), fixing)
	responseObject(t, e.operation(inv, "answer", "pr", "reply", "--url", url, "--reply-target-id", comment.View.ID))
	if r := e.operation(nil, "", "pr", "update", "--url", url, "--title", "wrong"); r.ExitCode == 0 {
		t.Fatal(r)
	}
}

func TestReviewRepliesRemainIndependentOfAuthorWork(t *testing.T) {
	e := newGitEntry(t)
	inv := e.chat()
	head := e.branch("review", "file", "new")
	other := e.s.Branvil.Agent("acme", "ben", "Ben", nil)
	defer other.Close()
	pull, err := other.CreatePull(t.Context(), gitRepo, branvil.NewPull{Title: "review", Head: "review", Base: "main"})
	if err != nil {
		t.Fatal(err)
	}
	url := pull.Target.URL
	author := execution.Item(e.s.Workspace, "ben", "pull_request", url)
	e.s.Boundary.Claim("author", author)
	if r := e.operation(inv, "", "pr", "update", "--url", url, "--title", "wrong"); r.ExitCode == 0 {
		t.Fatal(r)
	}
	readProcedure(t, e.s, inv, reviewing)
	inline := responseObject(t, e.operation(inv, "question", "pr", "review-comment", "--url", url, "--head", head, "--path", "file", "--side", "RIGHT", "--line", "1"))
	id := inline["id"].(string)
	reply, err := other.Reply(t.Context(), url, id, "answer")
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"reply", "--reply-target-id", id}, {"reaction", "add", "--comment-id", reply.View.ID, "--reaction", "ack"}} {
		body := ""
		if args[0] == "reply" {
			body = "thanks"
		}
		command := append([]string{"pr"}, args...)
		command = append(command, "--url", url)
		if r := e.operation(nil, body, command...); r.ExitCode == 0 || !strings.Contains(r.Stderr, "pull_request_review") {
			t.Fatal(r)
		}
		responseObject(t, e.operation(inv, body, command...))
	}
}

func (e *gitEntry) waitingTicket(status string) string {
	e.t.Helper()
	url := e.assigned("assigned")
	work := &host.Invocation{PersonID: "alex", RunID: status, WorkKind: "ticket", WorkIdentity: url}
	responseObject(e.t, e.operation(work, "@casey please send material", "ticket", "comment", "--url", url))
	responseObject(e.t, e.operation(work, "request", "task", "complete", "--status", status, "--waiting-for", "casey"))
	e.s.Boundary.Release(work.RunID)
	return url
}

func (e *gitEntry) interactiveTicket(url string) {
	e.t.Helper()
	if _, err := e.agent().UpdateTicket(e.t.Context(), url, branvil.AgentTicketUpdate{
		Patch: branvil.TicketPatch{Interactive: new(true)},
	}); err != nil {
		e.t.Fatal(err)
	}
}

// pushCurrent commits to the seed's checked-out branch and pushes it as an
// interactive client does.
func (e *gitEntry) pushCurrent(data map[string]any, branch string) {
	e.t.Helper()
	stage(e.t, e.seed, "change")
	gitIn(e.t, e.seed, "commit", "-qm", "change")
	data["head"] = gitIn(e.t, e.seed, "rev-parse", "HEAD")
	delete(data, "operation_id")
	path := filepath.Join(e.root, "change.bundle")
	gitIn(e.t, e.seed, "bundle", "create", path, branch)
	bundle, err := os.ReadFile(path)
	if err != nil {
		e.t.Fatal(err)
	}
	result, _ := e.exchange(protocol.MemberPush, data, bundle)
	if responseObject(e.t, result)["pushed"] != true {
		e.t.Fatal(result)
	}
}

func TestCurrentGitClaimsBeforeTheLocalCommitAndReleasesOnExit(t *testing.T) {
	e := newGitEntry(t)
	e.s.Boundary = new(execution.Boundary)
	url := e.waitingTicket("asking")
	update := func(inv *host.Invocation) protocol.MemberResult {
		return e.operation(inv, "", "ticket", "update", "--url", url, "--title", "next")
	}
	refused := func(r protocol.MemberResult) {
		t.Helper()
		if r.ExitCode == 0 || !strings.Contains(r.Stderr, url) {
			t.Fatal(r)
		}
	}
	refused(update(nil))
	e.interactiveTicket(url)
	refused(update(&host.Invocation{PersonID: "alex", RunID: "other", WorkKind: "command"}))
	branch := "ticket/" + lastSegment(url)
	data := map[string]any{"remotes": []any{e.s.Branvil.BaseURL + "/git/" + gitRepo + ".git"}, "branch": branch, "operation_id": "one"}
	result, _ := e.exchange(protocol.MemberIdentity, data, nil)
	responseObject(t, result)
	refused(update(nil))
	result, _ = e.exchange(protocol.MemberRelease, data, nil)
	responseObject(t, result)
	responseObject(t, update(nil))
	gitIn(t, e.seed, "checkout", "-qb", branch)
	e.pushCurrent(data, branch)
	pr := responseObject(t, e.operation(nil, "body", "pr", "create", "--repo", gitRepo, "--head", branch, "--title", "change", "--issue-url", url))
	responseObject(t, e.operation(nil, "", "pr", "update", "--url", pr["url"].(string), "--title", "updated"))
}

// awaitingPull is an open pull request of urls whose required checks a run of
// kind and subject left running; an empty subject is the pull request itself.
func (e *gitEntry) awaitingPull(branch, kind, subject string, urls ...string) string {
	e.t.Helper()
	e.commitMain(".guildbotics-ci.toml", pipeline(true))
	e.branch(branch, "file", "change")
	links := make([]branvil.LinkInput, 0, len(urls))
	for _, url := range urls {
		links = append(links, branvil.LinkInput{URL: url, Closes: true})
	}
	pull, err := e.agent().CreatePull(e.t.Context(), gitRepo, branvil.NewPull{Head: branch, Base: "main", Title: "change", Tickets: links})
	if err != nil {
		e.t.Fatal(err)
	}
	url := pull.Target.URL
	if subject == "" {
		subject = url
	}
	work := &host.Invocation{PersonID: "alex", RunID: "waiting", WorkKind: kind, WorkIdentity: subject}
	responseObject(e.t, e.operation(work, "", "pr", "update", "--url", url, "--title", "waiting"))
	responseObject(e.t, e.operation(work, "waiting", "checks", "await"))
	return url
}

func (e *gitEntry) refusedAsBusy(r protocol.MemberResult, url string) {
	e.t.Helper()
	if r.ExitCode == 0 || !strings.Contains(r.Stderr, url) {
		e.t.Fatal(r)
	}
}

func TestInteractiveSessionTakesOverAChecksWait(t *testing.T) {
	e := newGitEntry(t)
	e.s.Boundary = new(execution.Boundary)
	ticket := e.assigned("wait")
	branch := "ticket/" + lastSegment(ticket)
	pull := e.awaitingPull(branch, "ticket", ticket, ticket)
	update := func(inv *host.Invocation) protocol.MemberResult {
		return e.operation(inv, "", "ticket", "update", "--url", ticket, "--title", "next")
	}
	command := &host.Invocation{PersonID: "alex", RunID: "command", WorkKind: "command", WorkIdentity: "report",
		RegisteredFor: func(string) (bool, error) { return true, nil }}
	view, err := e.agent().TicketView(t.Context(), ticket)
	if err != nil {
		t.Fatal(err)
	}
	e.refusedAsBusy(update(nil), ticket)
	e.refusedAsBusy(update(command), ticket)
	e.refusedAsBusy(e.operation(command, "result", "ticket", "comment", "--url", ticket, "--delivery-revision", strconv.FormatUint(view.Revision, 10)), ticket)

	e.interactiveTicket(ticket)
	e.refusedAsBusy(update(command), ticket)
	key := execution.Item(e.s.Workspace, "alex", "ticket", ticket)
	e.s.Boundary.Claim("active", key)
	e.refusedAsBusy(update(nil), ticket)
	e.s.Boundary.Release("active")

	responseObject(t, update(nil))
	responseObject(t, e.operation(nil, "", "pr", "update", "--url", pull, "--title", "updated"))
	data := map[string]any{"remotes": []any{e.s.Branvil.BaseURL + "/git/" + gitRepo + ".git"}, "branch": branch, "operation_id": "commit"}
	result, _ := e.exchange(protocol.MemberIdentity, data, nil)
	responseObject(t, result)
	result, _ = e.exchange(protocol.MemberRelease, data, nil)
	responseObject(t, result)
	gitIn(t, e.seed, "checkout", "-q", branch)
	e.pushCurrent(data, branch)

	patrol := func() *branvil.Task {
		t.Helper()
		records, err := observability.OpenRunStore(e.s.Workspace).MemberRecords("alex")
		if err != nil {
			t.Fatal(err)
		}
		task, err := e.agent().RefreshPullRequest(t.Context(), pull, runhistory.Read("alex", records))
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	if task := patrol(); task != nil {
		t.Fatal(task)
	}
	if _, err := e.agent().UpdateTicket(t.Context(), ticket, branvil.AgentTicketUpdate{Patch: branvil.TicketPatch{Interactive: new(false)}}); err != nil {
		t.Fatal(err)
	}
	if task := patrol(); task == nil || task.TriggerReason != "pull_request_checks" || task.Resumes == nil || task.Resumes.WorkKind != "ticket" || task.Resumes.WorkIdentity != ticket {
		t.Fatal(task)
	}
	e.refusedAsBusy(update(nil), ticket)

	e.interactiveTicket(ticket)
	pause := execution.Instruction{Owner: "alex", Kind: "ticket", URL: ticket, Action: "pause", Service: "desktop", Event: "pause", Position: "1"}
	if err := e.s.Boundary.Instructions.Enqueue(e.s.Workspace, []execution.Instruction{pause}, func([]execution.Instruction) error { return nil }); err != nil {
		t.Fatal(err)
	}
	e.refusedAsBusy(update(nil), ticket)
}

func TestInteractiveSessionTakesOverAPullWithOneInteractiveTicket(t *testing.T) {
	for _, kind := range []string{"pull_request", "ticket"} {
		t.Run(kind, func(t *testing.T) {
			e := newGitEntry(t)
			e.s.Boundary = new(execution.Boundary)
			// The pull request is its own work with two tickets of its author.
			waiting, paired, subject := e.assigned("waiting"), e.assigned("paired"), ""
			interactive := paired
			if kind == "ticket" {
				interactive = e.ticket("parent", nil)
				paired, subject = e.ticket("paired", &interactive), waiting
			}
			pull := e.awaitingPull("topic", kind, subject, waiting, paired)
			update := func(args ...string) protocol.MemberResult {
				return e.operation(nil, "", append([]string{"pr", "update", "--url", pull}, args...)...)
			}
			if r := update("--title", "wrong"); r.ExitCode == 0 {
				t.Fatal(r)
			}
			e.interactiveTicket(interactive)
			responseObject(t, update("--title", "updated"))
			responseObject(t, update("--issue-url", waiting, "--issue-url", paired, "--closes-issue"))
			data := map[string]any{"remotes": []any{e.s.Branvil.BaseURL + "/git/" + gitRepo + ".git"}, "branch": "topic", "operation_id": "commit"}
			result, _ := e.exchange(protocol.MemberIdentity, data, nil)
			responseObject(t, result)
			if kind == "ticket" {
				// Patrol still selects the ticket itself.
				e.refusedAsBusy(e.operation(nil, "", "ticket", "update", "--url", waiting, "--title", "wrong"), waiting)
			}
		})
	}
}

func TestInteractiveSessionAnswersItsPull(t *testing.T) {
	e := newGitEntry(t)
	e.s.Boundary = new(execution.Boundary)
	ticket := e.assigned("pair on it")
	e.interactiveTicket(ticket)
	e.branch("topic", "file", "topic")
	pull, err := e.agent().CreatePull(t.Context(), gitRepo, branvil.NewPull{Head: "topic", Base: "main", Title: "topic",
		Tickets: []branvil.LinkInput{{URL: ticket, Closes: true}}})
	if err != nil {
		t.Fatal(err)
	}
	url := pull.Target.URL
	other := e.s.Branvil.Agent("acme", "ben", "Ben", nil)
	defer other.Close()
	comment, err := other.CommentPull(t.Context(), url, "question", nil)
	if err != nil {
		t.Fatal(err)
	}
	responseObject(t, e.operation(nil, "", "pr", "update", "--url", url, "--title", "updated"))
	known := protocol.MemberKnown
	for _, request := range []protocol.MemberRequest{
		{Arguments: []string{"pr", "comment", "--person", "alex", "--url", url, "--content-stdin"}, Stdin: "answer", InteractiveThreadKey: "reply"},
		{Arguments: []string{"git", "push", "--person", "alex", "--repo-path", "/caller", "--workspace-mode", "current"}, InteractiveThreadKey: "push", Phase: &known,
			Data: map[string]any{"remotes": []any{e.s.Branvil.BaseURL + "/git/" + gitRepo + ".git"}, "branch": "topic", "operation_id": "push"}},
	} {
		request.InteractiveHost = "fixture"
		wantProcedures(t, e.s.Execute(t.Context(), request, false, nil, nil).Result, handling, fixing)
	}
	responseObject(t, e.operation(nil, "", "pr", "reaction", "add", "--url", url, "--comment-id", comment.View.ID, "--reaction", "ack"))
	if view, err := e.agent().PullView(t.Context(), url); err != nil || len(view.Unanswered) != 0 {
		t.Fatal(view, err)
	}
}

func TestInteractiveCloseRespectsActiveAssignment(t *testing.T) {
	e := newGitEntry(t)
	inv := e.chat()
	url := e.assigned("assigned")
	responseObject(t, e.operation(inv, "chat", "ticket", "comment", "--url", url))
	closeTicket := func(url string) protocol.MemberResult {
		return e.operation(nil, "", "ticket", "update", "--url", url, "--state", "closed", "--state-reason", "completed", "--human-approved")
	}
	if result := closeTicket(url); result.ExitCode == 0 || !strings.Contains(result.Stderr, url) {
		t.Fatal(result)
	}
	ticket, err := e.agent().TicketView(t.Context(), url)
	if err != nil || ticket.State != "open" {
		t.Fatal(ticket, err)
	}
	free := e.ticket("unassigned", nil)
	responseObject(t, e.operation(inv, "draft", "ticket", "update", "--url", free))
	if r := closeTicket(free); r.ExitCode == 0 || !strings.Contains(r.Stderr, free) {
		t.Fatal(r)
	}
	e.s.Boundary.Release(inv.RunID)
	responseObject(t, closeTicket(free))
}

func TestChatPullMentionUsesReviewWork(t *testing.T) {
	e := newGitEntry(t)
	inv := e.chat()
	e.branch("mention", "file", "new")
	other := e.s.Branvil.Agent("acme", "ben", "Ben", nil)
	defer other.Close()
	pull, err := other.CreatePull(t.Context(), gitRepo, branvil.NewPull{Title: "mention", Head: "mention", Base: "main"})
	if err != nil {
		t.Fatal(err)
	}
	url := pull.Target.URL
	if _, err = other.CommentPull(t.Context(), url, "@alex please check", nil); err != nil {
		t.Fatal(err)
	}
	responseObject(t, e.operation(inv, "checked", "pr", "comment", "--url", url))
	if !e.s.Boundary.HasWork(execution.Item(e.s.Workspace, "alex", "pull_request_review", url)) {
		t.Fatal("review not reserved")
	}
	e.s.Boundary.Release(inv.RunID)
	if task, err := e.agent().RefreshPullRequest(t.Context(), url, branvil.RunHistory{}); err != nil || task != nil {
		t.Fatal(task, err)
	}
}

func TestChatForwardsOnlyTheTeamsEventsAndCanStillChangeFreeTicket(t *testing.T) {
	e := newGitEntry(t)
	inv := e.chat()
	busy, free := e.assigned("busy"), e.assigned("free")
	memberFile(t, e.s.Workspace+"/.guildbotics/state/chat_state/local/alex/pending_events/general.json", `{"events":[
 {"event_id":"b","message_id":"2","thread_id":"thread","occurred_at":"2026-05-01T00:00:02Z","author_id":"local-ben","text":"second"},
 {"event_id":"stranger","message_id":"4","thread_id":"thread","occurred_at":"2026-05-01T00:00:04Z","author_id":"stranger","text":"ignore"},
 {"event_id":"bot","message_id":"3","thread_id":"thread","occurred_at":"2026-05-01T00:00:03Z","author_id":"another","text":"ignore","is_bot_message":true},
 {"event_id":"original","message_id":"1","thread_id":"thread","occurred_at":"2026-05-01T00:00:01Z","author_id":"local-casey","text":"  原文  "}]}`)
	responseObject(t, e.operation(inv, "", "chat", "updates"))
	e.s.Boundary.Claim("working", execution.Item(e.s.Workspace, "alex", "ticket", busy))
	forward := func(url string) protocol.MemberResult {
		return e.operation(inv, "", "task", "forward", "--kind", "ticket", "--url", url)
	}
	at := base.FormatRFC3339(e.s.Now())
	done := observability.RunRecord{RunID: "finished", WorkKind: "ticket", MemberID: "alex", DeviceID: "test", ExecutionMode: observability.Autonomous,
		WorkIdentity: observability.WorkIdentity{"ticket_url": free}, StartedAt: at, FinishedAt: &at, Status: observability.Succeeded,
		Result: &observability.RunResult{SubjectType: "ticket", SubjectID: free, Status: observability.Done}}
	if err := base.NewSharedWrites(e.s.IdentityRoot, e.s.Workspace).Transaction(func(w *base.Writer) error {
		_, err := observability.OpenRunStore(e.s.Workspace).Start(w, done, observability.Redactor{})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if r := forward(free); r.ExitCode == 0 || !strings.Contains(r.Stderr, base.T("en", "cli.member.forward_inactive", "url", free)) {
		t.Fatal(r)
	}
	if r := forward(free + "000"); r.ExitCode == 0 || r.Stderr == "" {
		t.Fatal(r)
	}
	for range 2 {
		if result := e.operation(inv, "", "ticket", "update", "--url", busy, "--title", "summary"); result.ExitCode == 0 || !strings.Contains(result.Stderr, base.T("en", "cli.member.instruction_sent", "person", "alex", "url", busy)) {
			t.Fatal(result)
		}
	}
	responseObject(t, e.operation(inv, "", "ticket", "update", "--url", free, "--title", "changed"))
	for url, title := range map[string]string{busy: "busy", free: "changed"} {
		view, err := e.agent().TicketView(t.Context(), url)
		if err != nil || view.Title != title {
			t.Fatal(view, err)
		}
	}
	other, err := e.agent().CreateTicket(t.Context(), gitRepo, branvil.NewTicket{Title: "other", Assignee: new("ben")})
	if err != nil {
		t.Fatal(err)
	}
	url := other.Target.URL
	e.s.Boundary.Claim("another", execution.Item(e.s.Workspace, "ben", "ticket", url))
	prefs := e.s.Workspace + "/.guildbotics/config/team/members/ben/member.yml"
	memberFile(t, prefs, "is_active: false\n")
	if r := forward(url); r.ExitCode != 1 || !strings.Contains(r.Stderr, base.T("en", "cli.member.inactive_agent", "person", "ben")) {
		t.Fatal(r)
	}
	memberFile(t, prefs, "is_active: true\n")
	if result := e.operation(inv, "", "ticket", "update", "--url", url, "--title", "ignored"); result.ExitCode == 0 {
		t.Fatal(result)
	}
	var restored execution.Instructions
	if forwarded, err := restored.Pending(e.s.Workspace, "ben"); err != nil || len(forwarded) != 2 || forwarded[0].URL != url || forwarded[0].Receiver != "alex" {
		t.Fatal(forwarded, err)
	}
	rows, err := restored.Pending(e.s.Workspace, "alex")
	if err != nil || len(rows) != 2 || rows[0].Text != "  原文  " || rows[1].Text != "second" || rows[0].Thread != "thread" || rows[0].URL != busy {
		t.Fatal(rows, err)
	}
}

// What people outside the team wrote during a run is read as its material.
func TestATurnReadsOthersPosts(t *testing.T) {
	e := newGitEntry(t)
	inv := e.chat()
	memberFile(t, e.s.Workspace+"/.guildbotics/state/chat_state/local/alex/pending_events/general.json", `{"events":[
 {"event_id":"stranger-post","message_id":"9","thread_id":"thread","occurred_at":"2026-05-01T00:00:09Z","author_id":"stranger","text":"outside"}]}`)
	if r := e.operation(inv, "", "chat", "updates"); r.ExitCode != 0 || !strings.Contains(r.Stdout, "outside") {
		t.Fatal(r)
	}
}

// While the Hub has several people, whichever workspace registers them, no
// post of theirs instructs, stops or resumes work.
func TestNoPersonInstructsWorkWhileTheHubHasSeveral(t *testing.T) {
	e := newGitEntry(t)
	inv := e.chat()
	url := e.assigned("busy")
	e.s.Boundary.Claim("working", execution.Item(e.s.Workspace, "alex", "ticket", url))
	memberFile(t, e.s.Workspace+"/.guildbotics/state/chat_state/local/alex/pending_events/general.json", `{"events":[
 {"event_id":"original","message_id":"1","thread_id":"thread","occurred_at":"2026-05-01T00:00:01Z","author_id":"local-casey","text":"change"}]}`)
	responseObject(t, e.operation(inv, "", "chat", "updates"))
	memberFile(t, e.s.IdentityRoot+"/.guildbotics/config/team/members/dana/identity.yml", "person_id: dana\nname: Dana\nperson_type: human\n")
	for _, args := range [][]string{{"forward"}, {"pause", "--event-id", "original"}, {"resume", "--event-id", "original"}} {
		if r := e.operation(inv, "", append([]string{"task", args[0], "--kind", "ticket", "--url", url}, args[1:]...)...); r.ExitCode == 0 {
			t.Errorf("%s: %v", args[0], r)
		}
	}
	if pending, err := e.s.Boundary.Instructions.Pending(e.s.Workspace, "alex"); err != nil || len(pending) != 0 {
		t.Fatal(pending, err)
	}
}

// The account of a person who was made an AI member is not that member's.
func TestAnAccountLeftInAnAIMembersFileInstructsNoWork(t *testing.T) {
	e := newGitEntry(t)
	memberFile(t, e.s.Workspace+"/.guildbotics/config/team/project.yml", "language: en\nservices:\n  chat_service: {name: slack}\n  code_hosting_service: {name: branvil}\n  ticket_service: {name: branvil}\n")
	inv := e.chat()
	inv.ChatSubject.Service, inv.ChatSubject.SelfUserID = "slack", "U0ALEX"
	url := e.assigned("busy")
	e.s.Boundary.Claim("working", execution.Item(e.s.Workspace, "alex", "ticket", url))
	memberFile(t, e.s.IdentityRoot+"/.guildbotics/config/team/members/ben/identity.yml", "person_id: ben\nname: Ben\nperson_type: agent\naccount_info: {slack_user_id: U0FORMER}\n")
	memberFile(t, e.s.IdentityRoot+"/.guildbotics/config/team/members/casey/identity.yml", "person_id: casey\nname: Casey\nperson_type: human\naccount_info: {slack_user_id: U0CASEY}\n")
	if err := NewReceiverHeartbeat(e.s.Workspace).Save("slack", "alex", "general", "ready", e.s.Now(), e.s.Now()); err != nil {
		t.Fatal(err)
	}
	for _, author := range []string{"U0FORMER", "U0CASEY"} {
		memberFile(t, e.s.Workspace+"/.guildbotics/state/chat_state/slack/alex/pending_events/general.json", `{"events":[
 {"event_id":"original","message_id":"1","thread_id":"thread","occurred_at":"2026-05-01T00:00:01Z","author_id":"`+author+`","text":"change"}]}`)
		responseObject(t, e.operation(inv, "", "chat", "updates"))
		told := e.operation(inv, "", "task", "forward", "--kind", "ticket", "--url", url)
		if pending, err := e.s.Boundary.Instructions.Pending(e.s.Workspace, "alex"); err != nil || len(pending) != map[string]int{"U0CASEY": 1}[author] {
			t.Fatal(author, pending, err, told)
		}
	}
}

func TestOwnerControlsActiveWorkFromChat(t *testing.T) {
	e := newGitEntry(t)
	inv := e.chat()
	url := e.assigned("pause")
	b := e.s.Boundary
	key := execution.Item(e.s.Workspace, "alex", "ticket", url)
	b.Claim("working", key)
	work := &host.Invocation{PersonID: "alex", WorkKind: "ticket", WorkIdentity: url, RunID: "working", Repair: true}
	processes, stop := e.vm.serve(t)
	defer stop()
	work.Cwd = e.clones
	prepare := func() string {
		return repoPath(t, e.s.Guest(t.Context(), []string{"git", "prepare", "--person", "alex", "--issue-url", url}, "", *work, processes))
	}
	path := prepare()
	stage(t, path, "pending change")
	queue := e.s.Workspace + "/.guildbotics/state/chat_state/local/alex/pending_events/general.json"
	events := `{"events":[
 {"event_id":"original","message_id":"1","thread_id":"thread","occurred_at":"2026-05-01T00:00:01Z","author_id":"local-casey","text":"pause"},
 {"event_id":"b","message_id":"2","thread_id":"thread","occurred_at":"2026-05-01T00:00:02Z","author_id":"local-ben","text":"change"}`
	memberFile(t, queue, events+"]}")
	responseObject(t, e.operation(inv, "", "chat", "updates"))
	control := func(action, id string) protocol.MemberResult {
		return e.operation(inv, "", "task", action, "--kind", "ticket", "--url", url, "--event-id", id)
	}
	responseObject(t, control("pause", "original"))
	batch, _ := b.NextInstruction("working", nil)
	if len(batch) != 1 || batch[0].Action != "pause" {
		t.Fatal(batch)
	}
	b.Instructions.Finish(key, work.RunID, batch, true)
	checkPausedUpdate := func(target string) {
		r := e.operation(inv, "", "ticket", "update", "--url", target, "--title", "change")
		if r.ExitCode == 0 || !strings.Contains(r.Stderr, base.T("en", "cli.member.instruction_paused", "url", target)) {
			t.Errorf("paused update: %v", r)
		}
	}
	checkPausedUpdate(url)
	pausedURL := e.waitingTicket("blocked")
	e.interactiveTicket(pausedURL)
	responseObject(t, e.operation(nil, "", "ticket", "update", "--url", pausedURL, "--title", "before pause"))
	responseObject(t, e.operation(inv, "", "task", "pause", "--kind", "ticket", "--url", pausedURL, "--event-id", "original"))
	if r := e.operation(nil, "", "ticket", "update", "--url", pausedURL, "--title", "change"); r.ExitCode == 0 || !strings.Contains(r.Stderr, pausedURL) {
		t.Fatal(r)
	}
	registered := &host.Invocation{PersonID: "alex", RunID: "delivery", WorkKind: "command", RegisteredFor: func(repo string) (bool, error) { return repo == gitRepo, nil }}
	if result := e.operation(registered, "material", "ticket", "comment", "--url", pausedURL, "--delivery-revision", "1"); result.ExitCode == 0 || !strings.Contains(result.Stderr, pausedURL) {
		t.Fatal(result)
	}
	if late, _ := b.NextInstruction("working", nil); len(late) != 0 {
		t.Fatalf("stopping turn received %+v", late)
	}

	if control("resume", "b").ExitCode == 0 {
		t.Fatal("non-owner resumed")
	}
	var restored execution.Instructions
	if paused, err := restored.Paused(key); err != nil || !paused {
		t.Fatal(paused, err)
	}
	other, err := e.agent().CreateTicket(t.Context(), gitRepo, branvil.NewTicket{Title: "other", Assignee: new("ben")})
	if err != nil {
		t.Fatal(err)
	}
	responseObject(t, e.operation(inv, "", "task", "pause", "--kind", "ticket", "--url", other.Target.URL, "--event-id", "original"))
	checkPausedUpdate(other.Target.URL)
	if got, err := b.Instructions.Pending(e.s.Workspace, "alex"); err != nil || len(got) != 0 {
		t.Fatal(got, err)
	}
	memberFile(t, queue, events+`,{"event_id":"c","message_id":"3","thread_id":"thread","occurred_at":"2026-05-01T00:00:03Z","author_id":"local-casey","text":"resume"}]}`)
	responseObject(t, e.operation(inv, "", "chat", "updates"))
	responseObject(t, control("resume", "c"))
	// A quick resume belongs to the next run, even before the old one exits.
	if late, _ := b.NextInstruction("working", nil); len(late) != 0 {
		t.Fatalf("stopping turn consumed resumed input: %+v", late)
	}
	responseObject(t, e.operation(work, "kept changes", "task", "complete", "--status", "done"))
	if got := responseObject(t, e.operation(work, "", "task", "status")); got["status"] != "done" {
		t.Fatal(got)
	}
	b.Release("working")
	if got, err := b.Instructions.Pending(e.s.Workspace, "alex"); err != nil || len(got) != 2 || got[0].Text != "change" || got[1].Action != "resume" {
		t.Fatal(got, err)
	}
	if paused, err := b.Instructions.Paused(key); err != nil || paused {
		t.Fatal(paused, err)
	}
	work.RunID = "resumed"
	if prepare() != path || gitIn(t, path, "show", ":readme") != "pending change" {
		t.Fatal("lost staged work")
	}
}

func TestChatReportsPausedPullAuthorAndReviewWork(t *testing.T) {
	e := newGitEntry(t)
	inv := e.chat()
	e.branch("paused", "file", "new")
	author := e.s.Branvil.Agent("acme", "ben", "Ben", nil)
	defer author.Close()
	pull, err := author.CreatePull(t.Context(), gitRepo, branvil.NewPull{Title: "paused", Head: "paused", Base: "main"})
	if err != nil {
		t.Fatal(err)
	}
	url := pull.Target.URL
	memberFile(t, e.s.Workspace+"/.guildbotics/state/chat_state/local/alex/pending_events/general.json", `{"events":[
 {"event_id":"original","message_id":"1","thread_id":"thread","occurred_at":"2026-05-01T00:00:01Z","author_id":"local-casey","text":"pause author and review"},
 {"event_id":"b","message_id":"2","thread_id":"thread","occurred_at":"2026-05-01T00:00:02Z","author_id":"local-casey","text":"change"}]}`)
	responseObject(t, e.operation(inv, "", "chat", "updates"))
	for _, kind := range []string{"pull_request", "pull_request_review"} {
		responseObject(t, e.operation(inv, "", "task", "pause", "--kind", kind, "--url", url, "--event-id", "original"))
		var result protocol.MemberResult
		if kind == "pull_request" {
			result = e.operation(inv, "", "pr", "update", "--url", url, "--title", "change")
		} else {
			result = e.operation(inv, "change", "pr", "comment", "--url", url)
		}
		if result.ExitCode == 0 || !strings.Contains(result.Stderr, base.T("en", "cli.member.instruction_paused", "url", url)) {
			t.Fatal(kind, result)
		}
	}
}

func TestChatReservesPullBeforeDroppingTicketLinks(t *testing.T) {
	e := newGitEntry(t)
	inv := e.chat()
	e.branch("change", "file", "body")
	ticket := e.assigned("first")
	pr := responseObject(t, e.operation(inv, "body", "pr", "create", "--repo", gitRepo, "--head", "change", "--title", "change", "--issue-url", ticket))
	url := pr["url"].(string)
	key := execution.Item(e.s.Workspace, "alex", "pull_request", url)
	drop := func() protocol.MemberResult {
		return e.operation(inv, "", "pr", "update", "--url", url, "--drop-issue-links")
	}
	b := e.s.Boundary
	b.Claim("patrol", key)
	if r := drop(); r.ExitCode == 0 {
		t.Fatal("removed links while patrol held the pull")
	}
	if links, err := e.agent().LinkedTickets(t.Context(), url); err != nil || len(links) != 1 {
		t.Fatal(links, err)
	}
	b.Release("patrol")
	responseObject(t, drop())
	if links, err := e.agent().LinkedTickets(t.Context(), url); err != nil || len(links) != 0 || !b.Owns(inv.RunID, key) {
		t.Fatal(links, err)
	}
}

func TestResumedCommandCompletesOnAuthorPause(t *testing.T) {
	for _, kind := range []string{"pull_request", "ticket"} {
		t.Run(kind, func(t *testing.T) {
			e := newGitEntry(t)
			chat := e.chat()
			var url string
			if kind == "ticket" {
				url = e.assigned("linked")
			} else {
				url = e.pull("topic")
			}
			work := &host.Invocation{PersonID: "alex", WorkKind: "tools/update-dependencies", WorkIdentity: "original-run", RunID: "resumed"}
			b := e.s.Boundary
			key := execution.Item(e.s.Workspace, "alex", kind, url)
			b.Claim(work.RunID, execution.Item(e.s.Workspace, "alex", work.WorkKind, work.WorkIdentity))
			b.Claim(work.RunID, key)
			memberFile(t, e.s.Workspace+"/.guildbotics/state/chat_state/local/alex/pending_events/general.json", `{"events":[
 {"event_id":"original","message_id":"1","thread_id":"thread","occurred_at":"2026-05-01T00:00:01Z","author_id":"local-casey","text":"pause"},
 {"event_id":"next","message_id":"2","thread_id":"thread","occurred_at":"2026-05-01T00:00:02Z","author_id":"local-casey","text":"resume"}]}`)
			responseObject(t, e.operation(chat, "", "chat", "updates"))
			control := func(action, event string) {
				responseObject(t, e.operation(chat, "", "task", action, "--kind", kind, "--url", url, "--event-id", event))
			}
			control("pause", "original")
			batch, _ := b.NextInstruction(work.RunID, nil)
			if len(batch) != 1 || batch[0].Action != "pause" {
				t.Fatal(batch)
			}
			b.Instructions.Finish(key, work.RunID, batch, true)
			other := *work
			other.RunID = "other"
			if e.operation(&other, "no evidence", "task", "complete", "--status", "done").ExitCode == 0 {
				t.Fatal("unrelated run bypassed completion checks")
			}
			if kind == "ticket" {
				control("resume", "next")
			}
			responseObject(t, e.operation(work, "kept changes", "task", "complete", "--status", "done"))
		})
	}
}

func TestRegisteredDeliveryToWaitingAssignee(t *testing.T) {
	e := newGitEntry(t)
	e.s.Boundary = new(execution.Boundary)
	person, lane := "alex", "in_progress"
	ticket, err := e.agent().CreateTicket(t.Context(), gitRepo, branvil.NewTicket{Title: "pending", Assignee: &person, Lane: &lane})
	if err != nil {
		t.Fatal(err)
	}
	url := ticket.Target.URL
	assigned, err := time.Parse(time.RFC3339Nano, ticket.View.Assignee.AssignedAt)
	if err != nil {
		t.Fatal(err)
	}
	e.s.Now = func() time.Time { return assigned }
	work := &host.Invocation{PersonID: person, RunID: "waiting", WorkKind: "ticket", WorkIdentity: url}
	responseObject(t, e.operation(work, "@casey please send material", "ticket", "comment", "--url", url))
	responseObject(t, e.operation(work, "request", "task", "complete", "--status", "asking", "--waiting-for", "casey"))
	records, err := observability.OpenRunStore(e.s.Workspace).MemberRecords(person)
	if err != nil {
		t.Fatal(err)
	}
	history := runhistory.Read(person, records)
	if task, err := e.agent().RefreshTicket(t.Context(), url, history); err != nil || task != nil {
		t.Fatal(task, err, history)
	}
	cmd := &host.Invocation{PersonID: person, RunID: "delivery", WorkKind: "command", WorkIdentity: "report"}
	args := []string{"ticket", "comment", "--url", url}
	if r := e.operation(cmd, "result", args...); r.ExitCode == 0 {
		t.Fatal(r)
	}
	view, err := e.agent().TicketView(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	args = append(args, "--delivery-revision", strconv.FormatUint(view.Revision, 10))
	if r := e.operation(cmd, "result", args...); r.ExitCode == 0 {
		t.Fatal(r)
	}
	cmd.RegisteredFor = func(repo string) (bool, error) { return repo == gitFork, nil }
	if r := e.operation(cmd, "result", args...); r.ExitCode == 0 {
		t.Fatal(r)
	}
	cmd.RegisteredFor = func(repo string) (bool, error) { return repo == gitRepo, nil }
	key := execution.Item(e.s.Workspace, person, "ticket", url)
	e.s.Boundary.Claim("active", key)
	if r := e.operation(cmd, "result", args...); r.ExitCode == 0 {
		t.Fatal(r)
	}
	e.s.Boundary.Release("active")
	responseObject(t, e.operation(cmd, "result", args...))
	args[len(args)-1] = strconv.FormatUint(view.Revision+1, 10)
	if r := e.operation(cmd, "result", args...); r.ExitCode == 0 {
		t.Fatal(r)
	}
	task, err := e.agent().RefreshTicket(t.Context(), url, history)
	if err != nil || task == nil || task.TriggerReason != "issue_comment" || len(task.Comments) != 2 {
		t.Fatal(task, err)
	}
}

// placed is a ticket's state, progress and assignee.
func (e *gitEntry) placed(url string) string {
	e.t.Helper()
	view, err := e.agent().TicketView(e.t.Context(), url)
	if err != nil {
		e.t.Fatal(err)
	}
	assignee := "nobody"
	if view.Assignee != nil {
		assignee = view.Assignee.Name
	}
	return view.State + " " + view.Lane + " " + assignee
}

// known is a ticket that is there already, with an assignee when given.
func (e *gitEntry) known(lane, assignee string) string {
	e.t.Helper()
	input := branvil.NewTicket{Title: "known", Lane: &lane}
	if assignee != "" {
		input.Assignee = &assignee
	}
	created, err := e.agent().CreateTicket(e.t.Context(), gitRepo, input)
	if err != nil {
		e.t.Fatal(err)
	}
	return created.Target.URL
}

// Without a person's approval a member files a ticket nobody starts or one of
// their own to start, takes up an unassigned New or Ready ticket, and closes
// their own.
func TestMemberPlacesTicketsWithoutApproval(t *testing.T) {
	e := newGitEntry(t)
	e.s.Boundary = new(execution.Boundary)
	run := &host.Invocation{PersonID: "alex", RunID: "ticket-run", WorkKind: "ticket", WorkIdentity: e.assigned("current")}
	readProcedure(t, e.s, run, creating)
	for _, tc := range []struct{ options, want string }{
		{"--lane new --interactive", "open new nobody"},
		{"--lane new --parent " + run.WorkIdentity, "open ready nobody"},
		{"--lane ready --assignee alex", "open ready alex"},
		{"", "ticket_create"},
		{"--lane new --assignee alex", "ticket_create"},
		{"--lane ready", "ticket_create"},
		{"--lane ready --assignee ben", "ticket_create"},
		{"--lane in_progress --assignee alex", "ticket_create"},
	} {
		r := e.operation(run, "body", append([]string{"ticket", "create", "--tracker", gitRepo, "--title", "found"}, strings.Fields(tc.options)...)...)
		if strings.HasPrefix(tc.want, "open ") {
			if got := e.placed(responseObject(t, r)["url"].(string)); got != tc.want {
				t.Errorf("create %s: %s", tc.options, got)
			}
		} else if r.ExitCode == 0 || !strings.Contains(r.Stderr, base.T("en", "cli.member.human_approval_required", "action", base.T("en", "cli.member."+tc.want))) {
			t.Errorf("create %s: %#v", tc.options, r)
		}
	}
	for _, tc := range []struct {
		inv                           *host.Invocation // nil is an interactive session
		lane, assignee, options, want string
	}{
		{run, "new", "", "--lane ready --assignee alex", "open ready alex"},
		{run, "ready", "alex", "--state closed --state-reason completed", "closed done alex"},
		{run, "new", "", "--lane ready", "ticket_assignment_lane"},
		{run, "new", "", "--lane ready --assignee ben", "ticket_assignment_lane"},
		{nil, "new", "", "--lane in_progress --assignee alex", "ticket_assignment_lane"},
		{run, "ready", "", "--lane ready --assignee alex", "open ready alex"},
		{run, "ready", "ben", "--lane ready --assignee alex", "ticket_assignment_lane"},
		{run, "in_progress", "", "--lane ready --assignee alex", "ticket_assignment_lane"},
		{run, "new", "alex", "--lane ready --assignee alex", "ticket_assignment_lane"},
		{run, "new", "", "--state closed", "ticket_state"},
		{run, "ready", "ben", "--state closed", "ticket_state"},
		{run, "ready", "alex", "--state open", "ticket_state"},
		{run, "ready", "alex", "--interactive", "ticket_interactive"},
		{nil, "ready", "alex", "--before " + run.WorkIdentity, "ticket_order"},
	} {
		url := e.known(tc.lane, tc.assignee)
		before := e.placed(url)
		r := e.operation(tc.inv, "", append([]string{"ticket", "update", "--url", url}, strings.Fields(tc.options)...)...)
		if !strings.Contains(tc.want, " ") {
			if r.ExitCode == 0 || !strings.Contains(r.Stderr, base.T("en", "cli.member.human_approval_required", "action", base.T("en", "cli.member."+tc.want))) {
				t.Errorf("update %v: %#v", tc, r)
			}
			tc.want = before
		}
		if got := e.placed(url); got != tc.want {
			t.Errorf("update %v: %s %s", tc, got, r.Stderr)
		}
	}
	responseObject(t, e.operation(run, "", "ticket", "update", "--url", run.WorkIdentity, "--state", "closed", "--state-reason", "not_planned"))
	responseObject(t, e.operation(run, "Already fixed", "task", "complete", "--status", "done"))
	if got := e.placed(run.WorkIdentity); got != "closed done alex" {
		t.Error(got)
	}
}

// A change saved after the approval check stays, and the member's own update is
// refused.
func TestTicketChangedAfterTheApprovalCheckStays(t *testing.T) {
	e := newGitEntry(t)
	e.s.Boundary = new(execution.Boundary)
	current, storage := e.assigned("current"), e.s.Branvil.Store
	// A member's first command would wait to save its account instead.
	if err := e.s.Branvil.EnsureAgents([][2]string{{"ben", "Ben"}}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ lane, assignee, first, second string }{
		{"new", "", "ben --lane ready --assignee ben", "alex --lane ready --assignee alex"},
		{"ready", "alex", "alex --lane ready --assignee ben --human-approved", "alex --state closed"},
	} {
		url := e.known(tc.lane, tc.assignee)
		results := [2]chan protocol.MemberResult{make(chan protocol.MemberResult, 1), make(chan protocol.MemberResult, 1)}
		// While this write lasts, both commands read the ticket and then wait
		// to save, in this order.
		if err := storage.Write(func(*store.Writer) error {
			for i, update := range []string{tc.first, tc.second} {
				person, options, _ := strings.Cut(update, " ")
				args := append([]string{"ticket", "update", "--url", url, "--person", person}, strings.Fields(options)...)
				inv := host.Invocation{PersonID: person, RunID: person + "-run", WorkKind: "ticket", WorkIdentity: current}
				queued := storage.Stats().Snapshot().Writes.Queued
				go func() {
					results[i] <- e.s.Execute(t.Context(), protocol.MemberRequest{Arguments: args}, false, nil, &inv).Result
				}()
				for len(results[i]) == 0 && storage.Stats().Snapshot().Writes.Queued == queued {
					time.Sleep(time.Millisecond)
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		first, second := <-results[0], <-results[1]
		if got := e.placed(url); first.ExitCode != 0 || second.ExitCode == 0 || got != "open ready ben" {
			t.Errorf("%s: %s %#v %#v", tc.second, got, first, second)
		}
	}
}

func TestRegisteredCommandOnlyClosesItsOwnTickets(t *testing.T) {
	e := newGitEntry(t)
	e.s.Boundary = new(execution.Boundary)
	create := func(author, assignee string) string {
		agent := e.s.Branvil.Agent("acme", author, author, nil)
		defer agent.Close()
		result, err := agent.CreateTicket(t.Context(), gitRepo, branvil.NewTicket{Title: "question", Assignee: &assignee})
		if err != nil {
			t.Fatal(err)
		}
		return result.Target.URL
	}
	state := func(url string) string {
		view, err := e.agent().TicketView(t.Context(), url)
		if err != nil {
			t.Fatal(err)
		}
		return view.State + " " + view.Title
	}
	command := func(repo string) *host.Invocation {
		return &host.Invocation{PersonID: "alex", RunID: "report", WorkKind: "command", WorkIdentity: "report", RegisteredFor: func(path string) (bool, error) { return path == repo, nil }}
	}
	update := func(inv *host.Invocation, url string, args ...string) protocol.MemberResult {
		return e.operation(inv, "", append([]string{"ticket", "update", "--human-approved", "--url", url}, args...)...)
	}
	closed := []string{"--state", "closed", "--state-reason", "completed"}
	foreign, asked := create("ben", "ben"), create("alex", "ben")
	for name, c := range map[string]struct {
		inv  *host.Invocation
		url  string
		args []string
	}{
		"interactive":        {nil, asked, closed},
		"unregistered":       {command(""), asked, closed},
		"another repository": {command(gitFork), asked, closed},
		"another author":     {command(gitRepo), foreign, closed},
		"another change":     {command(gitRepo), asked, append([]string{"--title", "other"}, closed...)},
		"no closing":         {command(gitRepo), asked, []string{"--state", "open"}},
	} {
		if r := update(c.inv, c.url, c.args...); r.ExitCode == 0 || !strings.Contains(r.Stderr, c.url) || state(c.url) != "open question" {
			t.Errorf("%s: %v", name, r)
		}
	}
	// An account keeps the case it was made with; the work is of the person.
	create("Casey", "Casey")
	for person, url := range map[string]string{"ben": asked, "casey": create("alex", "Casey")} {
		e.s.Boundary.Claim("active", execution.Item(e.s.Workspace, person, "ticket", url))
		if r := update(command(gitRepo), url, closed...); r.ExitCode == 0 || state(url) != "open question" {
			t.Error("closed under a running turn", r)
		}
		e.s.Boundary.Release("active")
	}
	responseObject(t, update(command(gitRepo), asked, closed...))

	// The command's member may have the ticket too, and wait for an answer.
	own := create("alex", "alex")
	work := &host.Invocation{PersonID: "alex", RunID: "waiting", WorkKind: "ticket", WorkIdentity: own}
	responseObject(t, e.operation(work, "@casey please send material", "ticket", "comment", "--url", own))
	responseObject(t, e.operation(work, "request", "task", "complete", "--status", "asking", "--waiting-for", "casey"))
	e.s.Boundary.Release(work.RunID)
	if r := update(command(""), own, closed...); r.ExitCode == 0 {
		t.Error("closed waiting work without a registration", r)
	}
	responseObject(t, update(command(gitRepo), own, closed...))
	for _, url := range []string{asked, own} {
		if got := state(url); got != "closed question" {
			t.Error(url, got)
		}
	}
}

func TestUncheckedChatCannotWriteTicketsPullsOrAttachments(t *testing.T) {
	e := newGitEntry(t)
	inv := e.uncheckedChat()
	for _, result := range []protocol.MemberResult{
		e.operation(inv, "early", "ticket", "comment", "--url", e.assigned("ticket")),
		e.operation(inv, "early", "pr", "comment", "--url", e.pull("topic")),
		e.s.Execute(t.Context(), protocol.MemberRequest{Arguments: []string{"ticket", "attachment", "upload", "--person", "alex", "--repo", gitRepo, "--file", "note.txt"}, Data: map[string]any{"attachment_name": "note.txt"}}, false, strings.NewReader("note"), inv).Result,
	} {
		if result.ExitCode != 1 || !strings.Contains(result.Stderr, base.T("en", "cli.member.chat_updates.not_checked")) {
			t.Fatal(result)
		}
	}
}
