package branvil_test

import (
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
)

func TestAgentPullCoordinatesReviewReplyAndFeedback(t *testing.T) {
	t.Parallel()
	w, author, reviewer := agentFixture(t)
	ctx := t.Context()
	head := w.PushChange("feature", "README.md", "changed\nsecond line\n")
	create := agentResult[branvil.AgentPullCreated](t)
	opened := create(author.CreatePull(ctx, agentRepo, branvil.NewPull{Head: "feature", Title: "Change"}))
	p := opened.View
	if !opened.Created || p.Author != "rowan" || p.HeadSHA != head || p.Base != "main" || opened.Target.Label != "!1" {
		t.Fatalf("created %+v, view %+v", opened, p)
	}
	if duplicate := create(author.CreatePull(ctx, agentRepo, branvil.NewPull{Head: "feature", Title: "Changed name"})); duplicate.Created || duplicate.View.URL != p.URL || duplicate.View.Title != "Change" {
		t.Fatalf("create did not reuse the PR %+v", duplicate)
	}
	read := agentResult[branvil.ReadPage](t)
	page := read(reviewer.Read(ctx, branvil.PullRequestFiles, p.URL, nil, ""))
	file := decodeAgent[branvil.AgentFileChange](t, page.Items[0])
	if file.Path != "README.md" || !file.PatchComplete || len(file.CommentableLines) != 3 {
		t.Fatalf("file coordinates %+v", file)
	}
	left, right := file.CommentableLines[0], file.CommentableLines[2]
	if left.Side != "LEFT" || left.LeftLine == nil || *left.LeftLine != 1 || left.RightLine != nil ||
		right.Side != "RIGHT" || right.RightLine == nil || *right.RightLine != 2 || right.LeftLine != nil {
		t.Fatalf("line coordinates %+v %+v", left, right)
	}
	_, err := author.Review(ctx, p.URL, branvil.NewReview{Commit: head, Verdict: "approve"})
	requireAgentKey(t, err, "integrations.branvil.api.refused")
	_, err = reviewer.Review(ctx, p.URL, branvil.NewReview{Commit: strings.Repeat("0", 40), Verdict: "approve"})
	requireAgentKey(t, err, "integrations.branvil.api.head_moved")
	approved := agentResult[branvil.Written[*branvil.ReviewSubmitted]](t)(reviewer.Review(ctx, p.URL,
		branvil.NewReview{Commit: head, Verdict: "approve", Body: "looks good  "}))
	thread := agentResult[branvil.Written[*branvil.ThreadCommentView]](t)(reviewer.ReviewComment(ctx, p.URL, branvil.NewInline{
		Commit: head, Path: file.Path, Line: right.Line, Side: right.Side, Body: "Clarify this", StartLine: nil,
	}))
	comment := agentResult[branvil.Written[*branvil.CommentView]](t)(reviewer.CommentPull(ctx, p.URL, "One more question", nil))
	status := statusReason(t, base.WorkflowStatusFields{Reason: base.ReasonNotice, PersonID: "mira"})
	agentResult[branvil.Written[*branvil.CommentView]](t)(reviewer.CommentPull(ctx, p.URL, "internal status", &status))
	reply := agentResult[branvil.Written[*branvil.ThreadCommentView]](t)(author.Reply(ctx, p.URL, thread.View.ID, "Addressed\n"))
	if reply.View.ReplyToID == nil || *reply.View.ReplyToID != thread.View.ID || reply.View.Body != "Addressed" {
		t.Fatalf("reply %+v", reply.View)
	}
	other := w.Service.Agent("other", "mira", "Mira", nil)
	defer other.Close()
	if _, err := other.OwnCommentBody(ctx, approved.View.URL); !errors.Is(err, base.ErrServiceOutOfScope) {
		t.Fatalf("out-of-workspace review: %v", err)
	}
	body := agentResult[string](t)
	for url, want := range map[string]string{approved.View.URL: "looks good", thread.View.URL: "Clarify this", comment.View.URL: "One more question"} {
		if got := body(reviewer.OwnCommentBody(ctx, url)); got != want {
			t.Fatalf("notification body %q, want %q", got, want)
		}
	}
	if body(author.OwnCommentBody(ctx, reply.View.URL)) != "Addressed" || body(reviewer.OwnCommentBody(ctx, reply.View.URL)) != "" {
		t.Fatal("reply was not scoped to its author")
	}
	report := agentResult[*branvil.Readiness](t)(author.Readiness(ctx, p.URL, false, branvil.MaxAgentLogTail))
	if report.Feedback.Reviews.Count != 1 || report.Feedback.Reviews.Latest.ID != approved.View.ID ||
		report.Feedback.Comments.Count != 1 || report.Feedback.Comments.Latest.ID != comment.View.ID ||
		report.Feedback.ThreadComments.Count != 1 || report.Feedback.ThreadComments.Latest.ID != thread.View.ID {
		t.Fatalf("feedback %+v", report.Feedback)
	}
	wire := read(author.Read(ctx, branvil.PullRequestReadiness, p.URL, jsontext.Value(`{"failed_logs":true}`), ""))
	flattened := decodeAgent[struct {
		HeadSHA    string              `json:"head_sha"`
		Feedback   branvil.Feedback    `json:"feedback"`
		FailedLogs []branvil.FailedLog `json:"failed_logs"`
	}](t, wire.Items[0])
	if flattened.HeadSHA != head || !reflect.DeepEqual(flattened.Feedback, report.Feedback) || flattened.FailedLogs == nil || wire.Target.URL != p.URL {
		t.Fatalf("wire readiness %s", wire.Items[0])
	}
	for _, id := range []string{approved.View.ID, comment.View.ID, thread.View.ID} {
		result := agentResult[*branvil.ReactionAdded](t)(author.ReactPull(ctx, p.URL, id, base.ReactionAck))
		if result.ID != id {
			t.Fatalf("reaction target %+v", result)
		}
	}
	updated := agentResult[*branvil.PullView](t)(author.PullView(ctx, p.URL))
	if len(updated.Unanswered) != 0 {
		t.Fatalf("author's reactions did not clear feedback: %v", updated.Unanswered)
	}
}

func TestAgentPullPatrolLimitsNewHeadsAndRespectsDraftAndRequests(t *testing.T) {
	t.Parallel()
	w, a, b := agentFixture(t)
	ctx := t.Context()
	head := w.PushChange("feature", "feature.txt", "one")
	p := agentResult[branvil.AgentPullCreated](t)(a.CreatePull(ctx, agentRepo, branvil.NewPull{Head: "feature", Title: "Feature"})).View
	pullPath := w.PullPath(p.Number)
	repo := w.OK(w.RepoPath(), w.Owner)
	w.Want(200, "PATCH", w.RepoPath(), w.Owner, map[string]any{"revision": repo.N("revision"), "review_rounds": 1})
	history := branvil.RunHistory{}
	list := agentResult[[]branvil.Task](t)
	if got := list(b.PullRequestCandidates(ctx, history)); len(got) != 0 {
		t.Fatalf("unrelated reviewer candidates %+v", got)
	}
	// Requests are consumed by a submitted review. A later head then uses the configured limit.
	w.Want(200, "PUT", pullPath+"/reviewers/mira", w.Rowan, nil)
	if got := list(b.PullRequestCandidates(ctx, history)); len(got) != 1 || got[0].TriggerReason != "pull_request_review" {
		t.Fatalf("requested reviewer candidates %+v", got)
	}
	review := agentResult[branvil.Written[*branvil.ReviewSubmitted]](t)(b.Review(ctx, p.URL,
		branvil.NewReview{Commit: head, Verdict: "comment"})).View
	w.PushChange("feature", "feature.txt", "two")
	got := list(b.PullRequestCandidates(ctx, history))
	if len(got) != 1 || got[0].TriggerReason != "pull_request_review_limit" || *got[0].ReviewRounds != 1 {
		t.Fatalf("limited reviewer candidates %+v", got)
	}
	before := agentResult[*branvil.PullView](t)(a.PullView(ctx, p.URL))
	if before.Draft {
		t.Fatal("listing review limit drafted the PR")
	}
	w.Want(200, "PUT", pullPath+"/reviewers/mira", w.Rowan, nil)
	refresh := agentResult[*branvil.Task](t)
	if got := refresh(b.RefreshPullRequest(ctx, p.URL, history)); got == nil || got.TriggerReason != "pull_request_review" {
		t.Fatalf("renewed review request candidate %+v", got)
	}

	w.Want(200, "DELETE", pullPath+"/reviewers/mira", w.Rowan, nil)
	started := agentResult[time.Time](t)(time.Parse(time.RFC3339Nano, review.SubmittedAt))
	failed := statusReason(t, base.WorkflowStatusFields{Reason: base.ReasonFailed, PersonID: "mira"})
	held := branvil.NewRunHistory([]branvil.RecordedRun{{URL: p.URL, StartedAt: &started,
		States: []branvil.RecordedState{{URL: p.URL, Status: failed}}}})
	if got := refresh(b.RefreshPullRequest(ctx, p.URL, held)); got != nil {
		t.Fatalf("failed run was not held before Ready: %+v", got)
	}

	var outcomes [2]bool
	var errs [2]error
	var group sync.WaitGroup
	for i := range outcomes {
		group.Go(func() { outcomes[i], errs[i] = b.ConvertPullToDraft(ctx, p.URL) })
	}
	group.Wait()
	if errs[0] != nil || errs[1] != nil || outcomes[0] == outcomes[1] {
		t.Fatalf("concurrent draft transitions %v, %v", outcomes, errs)
	}
	if got := refresh(b.RefreshPullRequest(ctx, p.URL, history)); got != nil {
		t.Fatalf("draft candidate %+v", got)
	}
	w.Want(200, "PATCH", pullPath, w.Owner, map[string]any{"draft": false})
	for _, h := range []branvil.RunHistory{history, held} {
		if got := refresh(b.RefreshPullRequest(ctx, p.URL, h)); got == nil || got.TriggerReason != "pull_request_review" {
			t.Fatalf("Ready did not reset rounds or release the failed run: %+v", got)
		}
	}
}

func TestAgentAwaitedChecksResumeAfterFailureOrNewHead(t *testing.T) {
	t.Parallel()
	w, a, reviewer := agentFixture(t)
	ctx := t.Context()
	r := branviltest.NewRunner(w, "agent-ci")
	w.Land("pipeline", []branviltest.File{{Path: ".guildbotics-ci.toml", Content: branviltest.RequiredPipeline("check")}}, r)
	head := w.PushChange("feature", "feature.txt", "one")
	p := agentResult[branvil.AgentPullCreated](t)(a.CreatePull(ctx, agentRepo, branvil.NewPull{Head: "feature", Title: "Checked"})).View
	wait := statusReason(t, base.WorkflowStatusFields{Reason: base.ReasonAwaitingChecks, PersonID: "rowan",
		RunID: "id", Head: head, WorkKind: "ticket", WorkIdentity: "ticket-url"})
	run := branvil.RecordedRun{URL: p.URL, Completed: true, States: []branvil.RecordedState{{URL: p.URL, Status: wait}}}
	history := branvil.NewRunHistory([]branvil.RecordedRun{run})
	refresh := agentResult[*branvil.Task](t)
	claim := r.NextClaim()
	if got := refresh(a.RefreshPullRequest(ctx, p.URL, history)); got != nil {
		t.Fatalf("required checks still running %+v", got)
	}
	if got := refresh(a.RefreshPullRequest(ctx, p.URL, history.WithInstruction(p.URL))); got == nil || got.Resumes == nil || got.Resumes.RunID != "id" || got.Resumes.WorkIdentity != "ticket-url" {
		t.Fatalf("instruction during checks: %+v", got)
	}
	finishOK(t, r, claim, "failure")
	if got := refresh(reviewer.RefreshPullRequest(ctx, p.URL, history)); got != nil {
		t.Fatalf("another member resumed author's work after the checks ended: %+v", got)
	}
	got := refresh(a.RefreshPullRequest(ctx, p.URL, history))
	if got == nil || got.TriggerReason != "pull_request_checks" || got.Resumes == nil || got.Resumes.RunID != "id" ||
		got.Resumes.WorkKind != "ticket" || got.Resumes.WorkIdentity != "ticket-url" {
		t.Fatalf("failed checks wait result %+v", got)
	}
	readiness := agentResult[*branvil.Readiness](t)(a.Readiness(ctx, p.URL, true, 32))
	if readiness.RequiredChecks() == nil || *readiness.RequiredChecks() != branvil.HeadChecksFailed ||
		readiness.FailedLogs == nil || len(*readiness.FailedLogs) != 1 || (*readiness.FailedLogs)[0].Conclusion != "failure" ||
		(*readiness.FailedLogs)[0].Evidence == nil || (*readiness.FailedLogs)[0].Evidence.SHA != head {
		t.Fatalf("failure readiness %+v", readiness)
	}
	status := w.Checks(p.Number).S("required_checks")
	if status != string(*readiness.RequiredChecks()) {
		t.Fatalf("HTTP required checks %s versus agent %s", status, *readiness.RequiredChecks())
	}
	w.PushChange("feature", "feature.txt", "two")
	got = refresh(a.RefreshPullRequest(ctx, p.URL, history))
	if got == nil || got.TriggerReason != "pull_request_checks" {
		t.Fatalf("new head did not resume %+v", got)
	}
	after := time.Now()
	for _, delay := range []time.Duration{time.Hour, -time.Hour} {
		limited := statusReason(t, base.WorkflowStatusFields{Reason: base.ReasonRateLimited, PersonID: "rowan", RetryAfterAt: after.Add(delay).Format(time.RFC3339Nano)})
		held := branvil.NewRunHistory([]branvil.RecordedRun{run, {StartedAt: &after, States: []branvil.RecordedState{{URL: p.URL, Status: limited}}}})
		if task := refresh(a.RefreshPullRequest(ctx, p.URL, held)); (delay > 0 && task != nil) || (delay < 0 && (task == nil || task.Resumes == nil)) {
			t.Fatalf("checks after rate limit %v: %+v", delay, task)
		}
	}
	newHistory := branvil.NewRunHistory([]branvil.RecordedRun{run, {URL: p.URL, StartedAt: &after, Completed: true}})
	if got := refresh(a.RefreshPullRequest(ctx, p.URL, newHistory)); got != nil {
		t.Fatalf("later completed run did not consume wait %+v", got)
	}
	w.Want(http.StatusOK, "POST", w.PullPath(p.Number)+"/close", w.Rowan, nil)
	if got := refresh(a.RefreshPullRequest(ctx, p.URL, history)); got != nil {
		t.Fatalf("closed PR resumes work %+v", got)
	}
}

func TestAgentCollectingDraftsAndTicketResumeAfterMerge(t *testing.T) {
	t.Parallel()
	w, a, b := agentFixture(t)
	ctx := t.Context()
	ticket := agentResult[branvil.Written[*branvil.TicketView]](t)
	root := ticket(a.CreateTicket(ctx, agentRepo, branvil.NewTicket{Title: "Root"})).View
	parent := ticket(a.CreateTicket(ctx, agentRepo, branvil.NewTicket{Title: "Parent", Parent: &root.URL})).View
	child := ticket(a.CreateTicket(ctx, agentRepo, branvil.NewTicket{Title: "Child", Parent: &parent.URL,
		Assignee: stringPtr("rowan"), Lane: stringPtr("in_progress")})).View
	rootBranch, parentBranch := "ticket/"+root.Key, "ticket/"+parent.Key
	w.PushChange(rootBranch, "root.txt", "root")
	create := agentResult[branvil.AgentPullCreated](t)
	create(a.CreatePull(ctx, agentRepo, branvil.NewPull{Head: rootBranch, Base: "main", Title: "Collect at root", Draft: true}))
	baseFor := agentResult[string](t)
	if got := baseFor(a.TicketBase(ctx, agentRepo, child.Key)); got != rootBranch {
		t.Fatalf("child base %s, want %s while its immediate parent has no draft", got, rootBranch)
	}
	w.PushChange(parentBranch, "parent.txt", "parent")
	create(a.CreatePull(ctx, agentRepo, branvil.NewPull{Head: parentBranch, Base: "main", Title: "Collect at parent", Draft: true}))
	baseBranch := baseFor(a.TicketBase(ctx, agentRepo, child.Key))
	if baseBranch != parentBranch {
		t.Fatalf("child base %s, want %s", baseBranch, parentBranch)
	}
	refresh := agentResult[*branvil.Task](t)
	if task := refresh(a.RefreshTicket(ctx, child.URL, branvil.RunHistory{})); task == nil || task.TriggerReason != "working_lane" {
		t.Fatalf("working ticket without a linked PR: %+v", task)
	}
	w.PushChange("ticket/"+child.Key, "child.txt", "child")
	p := create(a.CreatePull(ctx, agentRepo, branvil.NewPull{Head: "ticket/" + child.Key, Title: "Child",
		Tickets: []branvil.LinkInput{{URL: child.URL}}})).View
	if p.Base != parentBranch {
		t.Fatalf("child created into %s, want %s", p.Base, parentBranch)
	}
	open := agentResult[[]string](t)(a.OpenPullRequests(ctx, agentRepo, p.Head))
	if !slices.Equal(open, []string{p.URL}) {
		t.Fatalf("open pulls %v", open)
	}
	links := agentResult[[]branvil.LinkView](t)(a.LinkedTickets(ctx, p.URL))
	if len(links) != 1 || links[0].URL != child.URL || links[0].Closes {
		t.Fatalf("links %v", links)
	}
	at := time.Now()
	historyFor := func(person, identity string, later ...branvil.RecordedRun) branvil.RunHistory {
		status := statusReason(t, base.WorkflowStatusFields{Reason: base.ReasonWorkRemaining,
			PersonID: person, WorkKind: "ticket", WorkIdentity: identity})
		return branvil.NewRunHistory(append([]branvil.RecordedRun{{URL: child.URL, StartedAt: &at, Completed: true,
			States: []branvil.RecordedState{{URL: child.URL, Status: status}}}}, later...))
	}
	history := historyFor("rowan", child.URL)
	for _, h := range []branvil.RunHistory{{}, history} {
		if got := refresh(a.RefreshTicket(ctx, child.URL, h)); got != nil {
			t.Fatalf("linked PR did not pause the working ticket: %+v", got)
		}
	}
	create(a.CreatePull(ctx, agentRepo, branvil.NewPull{Head: p.Head, Base: "main", Title: "Second base"}))
	_, err := a.CreatePull(ctx, agentRepo, branvil.NewPull{Head: p.Head, Title: "Ambiguous base"})
	requireAgentKey(t, err, "integrations.branvil.api.ambiguous_base")
	if open := agentResult[[]string](t)(a.OpenPullRequests(ctx, agentRepo, p.Head)); len(open) != 2 {
		t.Fatalf("ambiguous creation changed open requests: %v", open)
	}
	// Merge the collecting child into its parent. Its link is a reference.
	w.Want(200, "POST", w.PullPath(p.Number)+"/merge", w.Owner,
		map[string]any{"expected_head": p.HeadSHA, "expected_base": p.BaseSHA})
	if got := agentResult[*branvil.TicketView](t)(a.TicketView(ctx, child.URL)); got.State != "open" {
		t.Fatalf("merging a PR with a reference closed its ticket: %+v", got)
	}
	for _, h := range []branvil.RunHistory{historyFor("mira", child.URL), historyFor("rowan", parent.URL)} {
		if got := refresh(a.RefreshTicket(ctx, child.URL, h)); got != nil {
			t.Fatalf("unrelated recorded work resumed after merge: %+v", got)
		}
	}
	if got := refresh(a.RefreshTicket(ctx, child.URL, history)); got == nil || got.TriggerReason != "working_lane" {
		t.Fatalf("closed PR did not resume remainder %+v", got)
	}
	later := at.Add(time.Second)
	for _, reason := range []base.WorkflowStatusReason{base.ReasonAsking, base.ReasonBlocked, base.ReasonAwaitingChecks, base.ReasonCompleted} {
		status := statusReason(t, base.WorkflowStatusFields{Reason: reason, PersonID: "rowan", WorkKind: "ticket", WorkIdentity: child.URL})
		h := historyFor("rowan", child.URL, branvil.RecordedRun{URL: child.URL, StartedAt: &later, Completed: true, States: []branvil.RecordedState{{URL: child.URL, Status: status}}})
		if got := refresh(a.RefreshTicket(ctx, child.URL, h)); got != nil {
			t.Fatalf("reselected after %s: %+v", reason, got)
		}
	}
	agentResult[branvil.Written[*branvil.CommentView]](t)(b.CommentTicket(ctx, child.URL, "comment", nil))
	if got := refresh(a.RefreshTicket(ctx, child.URL, history)); got == nil || got.TriggerReason != "issue_comment" {
		t.Fatalf("comment did not take precedence %+v", got)
	}
	closed := agentResult[[]branvil.ClosedItem](t)(a.ClosedSince(ctx, at.Add(-time.Second), time.Now().Add(time.Second)))
	if !slices.ContainsFunc(closed, func(item branvil.ClosedItem) bool { return item.URL == p.URL && item.Kind == "pull_request" }) {
		t.Fatalf("closed items %+v", closed)
	}
}

func TestAgentPullUpdateLinksAndInteractiveAuthorBoundary(t *testing.T) {
	t.Parallel()
	w, a, b := agentFixture(t)
	ctx := t.Context()
	ticket := agentResult[branvil.Written[*branvil.TicketView]](t)
	parent := ticket(a.CreateTicket(ctx, agentRepo, branvil.NewTicket{Title: "Human work", Interactive: true})).View
	child := ticket(a.CreateTicket(ctx, agentRepo, branvil.NewTicket{Title: "Child", Parent: &parent.URL})).View
	head := w.PushChange("feature", "f", "f")
	p := agentResult[branvil.AgentPullCreated](t)(a.CreatePull(ctx, agentRepo, branvil.NewPull{Head: "feature", Title: "Pull",
		Tickets: []branvil.LinkInput{{URL: child.URL, Closes: true}}})).View
	agentResult[branvil.Written[*branvil.ReviewSubmitted]](t)(b.Review(ctx, p.URL,
		branvil.NewReview{Commit: head, Verdict: "comment", Body: "feedback"}))
	history := branvil.RunHistory{}
	refresh := agentResult[*branvil.Task](t)
	if got := refresh(a.RefreshPullRequest(ctx, p.URL, history)); got != nil {
		t.Fatalf("interactive author task %+v", got)
	}
	w.PushChange("feature", "f", "g")
	if got := refresh(b.RefreshPullRequest(ctx, p.URL, history)); got == nil || got.TriggerReason != "pull_request_review" {
		t.Fatalf("interactive work's reviewer task %+v", got)
	}
	update := agentResult[branvil.Written[*branvil.PullView]](t)
	body := "New body"
	updated := update(a.UpdatePull(ctx, p.URL, branvil.AgentPullUpdate{Body: &body})).View
	if len(updated.Tickets) != 1 || updated.Body != body {
		t.Fatalf("body change removed links %+v", updated)
	}
	_, err := a.UpdatePull(ctx, p.URL, branvil.AgentPullUpdate{
		Tickets: &[]branvil.LinkInput{{URL: "https://example.invalid/tickets/2", Closes: true}}})
	failure := requireAgentKey(t, err, "integrations.branvil.api.closes_foreign")
	if failure.Args()["repository"] != agentRepo || failure.Args()["url"] != "https://example.invalid/tickets/2" || !failure.IsUnsupported() {
		t.Fatalf("closing failure context %v", failure.Args())
	}
	prose := "Closes #" + child.Key
	update(a.UpdatePull(ctx, p.URL, branvil.AgentPullUpdate{Tickets: &[]branvil.LinkInput{}}))
	update(a.UpdatePull(ctx, p.URL, branvil.AgentPullUpdate{Body: &prose}))
	read := agentResult[branvil.ReadPage](t)
	readPull := func() branvil.PullView {
		return decodeAgent[branvil.PullView](t, read(a.Read(ctx, branvil.PullRequests, p.URL, nil, "")).Items[0])
	}
	if view := readPull(); view.Body != prose || len(view.Tickets) != 0 {
		t.Fatalf("ticket reference in prose changed explicit links: %+v", view)
	}
	update(a.UpdatePull(ctx, p.URL, branvil.AgentPullUpdate{Tickets: &[]branvil.LinkInput{{URL: child.URL}}}))
	before := readPull()
	if len(before.Tickets) != 1 || before.Tickets[0].URL != child.URL {
		t.Fatalf("missing existing reference before rejected update: %+v", before)
	}
	const otherRepo = "acme/other"
	w.Want(201, "POST", "/repos", w.Owner, map[string]any{"path": otherRepo})
	other := ticket(a.CreateTicket(ctx, otherRepo, branvil.NewTicket{Title: "Other repository"})).View
	_, err = a.UpdatePull(ctx, p.URL, branvil.AgentPullUpdate{Title: stringPtr("must not land"), Body: stringPtr("must not land"),
		Tickets: &[]branvil.LinkInput{{URL: other.URL, Closes: true}}})
	if failure := requireAgentKey(t, err, "integrations.branvil.api.closes_foreign"); !failure.IsUnsupported() {
		t.Fatalf("same-host cross-repository close refusal: %v", failure)
	}
	if after := readPull(); after.Title != before.Title || after.Body != before.Body || after.Revision != before.Revision ||
		!slices.Equal(after.Tickets, before.Tickets) {
		t.Fatalf("refused update changed the pull request: %+v", after)
	}
	update(a.UpdatePull(ctx, p.URL, branvil.AgentPullUpdate{Tickets: &[]branvil.LinkInput{{URL: other.URL}}}))
	page := read(a.Read(ctx, branvil.TicketPullRequests, other.URL, nil, ""))
	if len(page.Items) != 1 || decodeAgent[branvil.LinkedPull](t, page.Items[0]).URL != p.URL {
		t.Fatalf("same-host repository reference did not link back to the pull: %+v", page)
	}
	if got := refresh(a.RefreshPullRequest(ctx, p.URL, history)); got == nil || got.TriggerReason != "pull_request_feedback" {
		t.Fatalf("author task after unlink %+v", got)
	}
	outside := w.Service.Agent("outside", "rowan", "", nil)
	if got := refresh(outside.RefreshPullRequest(ctx, p.URL, history)); got != nil {
		t.Fatalf("outside scope candidate %+v", got)
	}
	_, err = outside.CommentPull(ctx, p.URL, "outside", nil)
	if !errors.Is(err, base.ErrServiceOutOfScope) {
		t.Fatalf("outside comment %v", err)
	}
	for _, key := range []string{"", "01", "0", "+1", "١", "12345678901"} {
		url := fmt.Sprintf("%s/workspaces/acme/repos/demo/pulls/%s", w.URL, key)
		_, err := a.PullView(ctx, url)
		requireAgentKey(t, err, "integrations.branvil.api.not_pull_request")
	}
}

func TestAgentUpstreamCreationNeedsPublicTextAndAlertsKeepTheirCursor(t *testing.T) {
	t.Parallel()
	w, gh := githubWorld(t)
	configureUpstream(w)
	w.Want(200, "PUT", "/members/mira/accounts/github", w.Owner, map[string]string{"token": fixtureWriter})
	a := w.Service.Agent(branviltest.WS, "mira", "", nil)
	ctx := t.Context()
	w.PushChange("feature", "f", "f")
	input := branvil.NewPull{Head: "feature", Title: "Private title", Body: "Private body"}
	_, err := a.CreatePull(ctx, agentRepo, input)
	requireAgentKey(t, err, "integrations.branvil.api.public_text_missing")
	if open := agentResult[[]string](t)(a.OpenPullRequests(ctx, agentRepo, input.Head)); len(open) != 0 {
		t.Fatalf("refused creation left %v", open)
	}
	input.PublicText = &branvil.PublicPullText{Title: "Public title", Body: "Public body"}
	create := agentResult[branvil.AgentPullCreated](t)
	p := create(a.CreatePull(ctx, agentRepo, input))
	input.PublicText = nil
	if reused := create(a.CreatePull(ctx, agentRepo, input)); reused.Created || reused.View.URL != p.View.URL {
		t.Fatalf("existing upstream pull was not reused %+v", reused)
	}
	endpoint := "/repos/octo/demo/dependabot/alerts"
	alert := func(id int) map[string]any {
		return map[string]any{"number": id, "state": "open", "created_at": "2026-10-20T08:00:00Z",
			"dependency":             map[string]any{"package": map[string]string{"name": "pkg-1", "ecosystem": "npm"}, "manifest_path": "package-lock.json"},
			"security_vulnerability": map[string]any{"severity": "high", "first_patched_version": map[string]string{"identifier": "2.0.0"}}}
	}
	gh.Checks(endpoint+"?state=open&per_page=2", struct {
		Body any
		Link string
	}{[]any{alert(1), alert(3)}, "<https://github.test/dependabot/alerts?after=cursor%2B1>; rel=\"next\""})
	gh.Checks(endpoint+"?state=open&per_page=2&after=cursor%2B1", []any{alert(5)})
	gh.Checks(endpoint+"/1?", alert(1))
	read := agentResult[branvil.ReadPage](t)
	params := jsontext.Value(`{"page_size":2}`)
	page := read(a.Read(ctx, branvil.DependencyAlerts, agentRepo, params, ""))
	if page.Continuation == nil || len(page.Items) != 2 {
		t.Fatalf("first alerts page %+v", page)
	}
	second := read(a.Read(ctx, branvil.DependencyAlerts, agentRepo, params, *page.Continuation))
	if len(second.Items) != 1 || decodeAgent[map[string]any](t, second.Items[0])["id"] != "5" || second.Continuation != nil {
		t.Fatalf("last alerts page %+v", second)
	}
	item := read(a.Read(ctx, branvil.DependencyAlerts, agentRepo, jsontext.Value(`{"id":"1"}`), ""))
	if len(item.Items) != 1 || decodeAgent[map[string]any](t, item.Items[0])["package"] != "pkg-1" {
		t.Fatalf("alert detail %+v", item)
	}
	for _, tc := range []struct{ query, operation string }{
		{`{}`, "upstream_dependency_alerts"},
		{`{"id":"99"}`, "upstream_dependency_alert"},
	} {
		_, err := a.Read(ctx, branvil.DependencyAlerts, agentRepo, jsontext.Value(tc.query), "")
		refused := requireAgentKey(t, err, "integrations.branvil.api.refused")
		if args := refused.Args(); args["operation"] != tc.operation || args["status"] != "409" ||
			args["code"] != "upstream_refused" || args["message"] == "" {
			t.Errorf("alert request %s: unexpected diagnostic %v", tc.query, args)
		}
	}
	_, err = a.Read(ctx, branvil.DependencyAlerts, agentRepo, jsontext.Value(`{"id":"1","page_size":2}`), "")
	if !errors.Is(err, base.ErrServiceInvalidParameters) {
		t.Fatalf("alert ID with page size %v", err)
	}
}

func TestAgentReadsArtifactAndRetryFromTheCurrentPullHead(t *testing.T) {
	t.Parallel()
	w, a, _ := agentFixture(t)
	ctx := t.Context()
	r := branviltest.NewRunner(w, "agent-artifacts")
	w.Land("setup", []branviltest.File{{Path: ciPipelineFile, Content: branviltest.ArtifactPipeline("test")}}, r)
	head := w.PushChange("feature", "f.txt", "one")
	p := agentResult[branvil.AgentPullCreated](t)(a.CreatePull(ctx, agentRepo, branvil.NewPull{Head: "feature", Title: "Pull"})).View
	claim := r.ClaimHead(head)
	if code, _ := r.Raw("POST", claim, "log", []byte("before\nlog tail")); code != 200 {
		t.Fatalf("log append status %d", code)
	}
	if code, _ := r.Raw("PUT", claim, "artifacts/report", ciZip()); code != 200 {
		t.Fatalf("artifact upload status %d", code)
	}
	finishOK(t, r, claim, "failure")
	dl := agentResult[branvil.Download[branvil.ArtifactRef]](t)(a.Artifact(ctx, p.URL, "report", len(ciZip())))
	if dl.Metadata.ID != head+"/report" || !slices.Equal(dl.Content, ciZip()) {
		t.Fatal("artifact did not come from the selected head")
	}
	_, err := a.Artifact(ctx, p.URL, "report", len(ciZip())-1)
	requireAgentKey(t, err, "integrations.branvil.api.artifact_too_large")
	report := agentResult[*branvil.Readiness](t)(a.Readiness(ctx, p.URL, true, 8))
	if report.FailedLogs == nil || len(*report.FailedLogs) != 1 || (*report.FailedLogs)[0].Log != "log tail" || !(*report.FailedLogs)[0].Truncated {
		t.Fatalf("job tail %+v", report.FailedLogs)
	}
	job := (*report.FailedLogs)[0]
	next := agentResult[string](t)(a.RetryJob(ctx, job.URL, branvil.RunnerSelection{}))
	if next == job.URL || !strings.HasPrefix(next, w.URL+"/workspaces/") {
		t.Fatalf("retry URL %q", next)
	}
	w.PushChange("feature", "f.txt", "two")
	_, err = a.Artifact(ctx, p.URL, "report", len(ciZip()))
	requireAgentKey(t, err, "integrations.branvil.api.not_found")
}

func TestAgentReadinessSurvivesMissingBaseAndIgnoresDraftOrClosedPulls(t *testing.T) {
	t.Parallel()
	w, a, reviewer := agentFixture(t)
	ctx := t.Context()
	w.PushChange("release", "release.txt", "release")
	w.Git("checkout", "-q", "main")
	head := w.PushChange("feature", "f.txt", "head")
	p := agentResult[branvil.AgentPullCreated](t)(a.CreatePull(ctx, agentRepo, branvil.NewPull{Head: "feature", Base: "release", Title: "Feature"})).View
	w.PushTo(agentRepo, ":refs/heads/release")
	read := agentResult[branvil.ReadPage](t)
	page := read(a.Read(ctx, branvil.PullRequestReadiness, p.URL, nil, ""))
	got := decodeAgent[map[string]any](t, page.Items[0])
	if got["base_sha"] != "" || got["head_sha"] != head || got["required_checks"] == nil {
		t.Fatalf("readiness after base deletion %v", got)
	}
	_, err := a.Read(ctx, branvil.TicketPullRequests, "https://example.invalid/tickets/1", nil, "")
	failure := requireAgentKey(t, err, "integrations.branvil.api.foreign_ticket")
	if !failure.IsUnsupported() {
		t.Fatal("foreign ticket read classification")
	}
	w.Want(200, "POST", w.PullPath(p.Number)+"/close", w.Rowan, nil)
	if agentResult[bool](t)(reviewer.ConvertPullToDraft(ctx, p.URL)) {
		t.Fatal("closed PR changed to draft")
	}
}

func TestAgentPullPatrolAnswersEachStatementAndLiftsOnlyItsHolds(t *testing.T) {
	t.Parallel()
	w, a, b := agentFixture(t)
	ctx := t.Context()
	head := w.PushChange("work", "f.txt", "a\n")
	p := agentResult[branvil.AgentPullCreated](t)(a.CreatePull(ctx, agentRepo, branvil.NewPull{Head: "work", Title: "Pull"})).View
	refresh := agentResult[*branvil.Task](t)
	comment := agentResult[branvil.Written[*branvil.CommentView]](t)
	review := agentResult[branvil.Written[*branvil.ReviewSubmitted]](t)
	review(b.Review(ctx, p.URL, branvil.NewReview{Commit: head, Verdict: "comment"}))
	if got := refresh(a.RefreshPullRequest(ctx, p.URL, branvil.RunHistory{})); got != nil {
		t.Fatalf("an empty review triggered feedback %+v", got)
	}
	thread := agentResult[branvil.Written[*branvil.ThreadCommentView]](t)(b.ReviewComment(ctx, p.URL,
		branvil.NewInline{Commit: head, Path: "f.txt", Side: "RIGHT", Line: 1, Body: "line question"}))
	if got := refresh(a.RefreshPullRequest(ctx, p.URL, branvil.RunHistory{})); got == nil || got.TriggerReason != "pull_request_feedback" {
		t.Fatalf("author's unresolved thread %+v", got)
	}
	hold := statusReason(t, base.WorkflowStatusFields{Reason: base.ReasonFailed, PersonID: "rowan"})
	now := time.Now().Truncate(time.Millisecond)
	run := branvil.RecordedRun{URL: p.URL, StartedAt: &now, States: []branvil.RecordedState{{URL: p.URL, Status: hold}}}
	history := branvil.NewRunHistory([]branvil.RecordedRun{run})
	notice := statusReason(t, base.WorkflowStatusFields{Reason: base.ReasonNotice, PersonID: "mira"})
	comment(b.CommentPull(ctx, p.URL, "notice", &notice))
	if got := refresh(a.RefreshPullRequest(ctx, p.URL, history)); got != nil {
		t.Fatalf("notice lifted failed run %+v", got)
	}
	// The host begins a run before this new ordinary message.
	for !time.Now().Truncate(time.Millisecond).After(now) {
		time.Sleep(time.Millisecond)
	}
	statement := comment(b.CommentPull(ctx, p.URL, "another question", nil))
	if got := refresh(a.RefreshPullRequest(ctx, p.URL, history)); got == nil || got.TriggerReason != "pull_request_feedback" {
		t.Fatalf("ordinary comment did not lift failed run %+v", got)
	}
	react := agentResult[*branvil.ReactionAdded](t)
	react(a.ReactPull(ctx, p.URL, statement.View.ID, base.ReactionAck))
	if got := refresh(a.RefreshPullRequest(ctx, p.URL, history)); got == nil || got.TriggerReason != "pull_request_feedback" {
		t.Fatalf("a reaction on another statement cleared the thread %+v", got)
	}
	reply := agentResult[branvil.Written[*branvil.ThreadCommentView]](t)(a.Reply(ctx, p.URL, thread.View.ID, "line answer"))
	if got := refresh(a.RefreshPullRequest(ctx, p.URL, history)); got != nil {
		t.Fatalf("answered author's thread %+v", got)
	}
	if got := refresh(b.RefreshPullRequest(ctx, p.URL, branvil.RunHistory{})); got == nil || got.TriggerReason != "pull_request_review" {
		t.Fatalf("reviewer's participated thread reply %+v", got)
	}
	react(b.ReactPull(ctx, p.URL, reply.View.ID, base.ReactionAck))
	if got := refresh(b.RefreshPullRequest(ctx, p.URL, branvil.RunHistory{})); got != nil {
		t.Fatalf("acknowledged review thread %+v", got)
	}
}

func TestAgentPrimaryLogFailuresTakePrecedenceOverCancelledAttempts(t *testing.T) {
	t.Parallel()
	w, a, _ := agentFixture(t)
	r := branviltest.NewRunner(w, "agent-log-fallback")
	ctx := t.Context()
	w.Land("jobs", []branviltest.File{{Path: ciPipelineFile, Content: branviltest.Pipeline("a", "b")}}, r)
	head := w.PushChange("branch", "f.txt", "one")
	p := agentResult[branvil.AgentPullCreated](t)(a.CreatePull(ctx, agentRepo, branvil.NewPull{Head: "branch", Title: "Checks"})).View
	one := r.ClaimHead(head)
	finishOK(t, r, one, "cancelled")
	read := agentResult[*branvil.Readiness](t)
	cancelled := read(a.Readiness(ctx, p.URL, true, branvil.MaxAgentLogTail)).FailedLogs
	if cancelled == nil || len(*cancelled) != 1 || (*cancelled)[0].Conclusion != "cancelled" {
		t.Fatalf("cancelled fallback %+v", cancelled)
	}
	two := r.ClaimHead(head)
	finishOK(t, r, two, "failure")
	failed := read(a.Readiness(ctx, p.URL, true, branvil.MaxAgentLogTail)).FailedLogs
	if failed == nil || len(*failed) != 1 || (*failed)[0].Conclusion != "failure" || (*failed)[0].JobID != two.S("attempt_id") {
		t.Fatalf("primary failed log %+v", failed)
	}
}

func TestAgentAwaitsOnlyRequiredChecks(t *testing.T) {
	t.Parallel()
	w, a, _ := agentFixture(t)
	ctx := t.Context()
	r := branviltest.NewRunner(w, "agent-optional")
	if attempt := r.Claim(); attempt != nil {
		t.Fatal("empty repository queued work")
	}
	w.Land("pipeline", []branviltest.File{{Path: ciPipelineFile, Content: branviltest.Pipeline("optional")}}, r)
	head := w.PushChange("branch", "f.txt", "one")
	p := agentResult[branvil.AgentPullCreated](t)(a.CreatePull(ctx, agentRepo, branvil.NewPull{Head: "branch", Title: "Optional"})).View
	wait := statusReason(t, base.WorkflowStatusFields{Reason: base.ReasonAwaitingChecks, PersonID: "rowan", RunID: "original",
		Head: head, WorkKind: "ticket", WorkIdentity: "ticket-url"})
	history := branvil.NewRunHistory([]branvil.RecordedRun{{URL: p.URL, Completed: true, States: []branvil.RecordedState{{URL: p.URL, Status: wait}}}})
	claim := r.ClaimHead(head)
	finishOK(t, r, claim, "failure")
	report := agentResult[*branvil.Readiness](t)(a.Readiness(ctx, p.URL, true, branvil.MaxAgentLogTail))
	if report.RequiredChecks() == nil || *report.RequiredChecks() != branvil.HeadChecksPassed ||
		report.FailedLogs == nil || len(*report.FailedLogs) != 1 {
		t.Fatalf("optional required checks %+v", report)
	}
	if task := agentResult[*branvil.Task](t)(a.RefreshPullRequest(ctx, p.URL, history)); task == nil || task.TriggerReason != "pull_request_checks" {
		t.Fatalf("optional failure held the PR %+v", task)
	}
}

func TestAgentPullPatrolLiftsHoldAfterEarlierThreadComment(t *testing.T) {
	t.Parallel()
	w, author, reviewer := agentFixture(t)
	ctx := t.Context()
	head := w.PushChange("feedback", "f.txt", "line one\nline two\n")
	p := agentResult[branvil.AgentPullCreated](t)(author.CreatePull(ctx, agentRepo, branvil.NewPull{Head: "feedback", Title: "Feedback"})).View
	inline := agentResult[branvil.Written[*branvil.ThreadCommentView]](t)
	old := inline(reviewer.ReviewComment(ctx, p.URL, branvil.NewInline{
		Commit: head, Path: "f.txt", Side: "RIGHT", Line: 1, Body: "Still needs an answer",
	})).View
	started := agentResult[time.Time](t)(time.Parse(time.RFC3339Nano, old.CreatedAt))
	status := statusReason(t, base.WorkflowStatusFields{Reason: base.ReasonFailed, PersonID: "rowan"})
	history := branvil.NewRunHistory([]branvil.RecordedRun{{URL: p.URL, StartedAt: &started,
		States: []branvil.RecordedState{{URL: p.URL, Status: status}}}})
	refresh := agentResult[*branvil.Task](t)
	if got := refresh(author.RefreshPullRequest(ctx, p.URL, history)); got != nil {
		t.Fatalf("old thread lifted the hold: %+v", got)
	}
	waitPastAgentTimestamp(started)
	recent := inline(reviewer.ReviewComment(ctx, p.URL, branvil.NewInline{
		Commit: head, Path: "f.txt", Side: "RIGHT", Line: 2, Body: "New feedback after the run",
	})).View
	inline(author.Reply(ctx, p.URL, recent.ID, "Answered this thread"))
	if got := refresh(author.RefreshPullRequest(ctx, p.URL, history)); got == nil || got.TriggerReason != "pull_request_feedback" {
		t.Fatalf("reviewer activity before the author's last reply did not lift the hold: %+v", got)
	}
}

// Branvil's timestamps have millisecond precision. Wait for the first
// representable instant strictly after the observed one before a new write.
func waitPastAgentTimestamp(at time.Time) {
	time.Sleep(time.Until(at.Truncate(time.Millisecond).Add(time.Millisecond)))
}

func TestAgentPullReadinessReportsRunningPassedAdvancedAndClosedHead(t *testing.T) {
	t.Parallel()
	w, a, _ := agentFixture(t)
	ctx := t.Context()
	runner := branviltest.NewRunner(w, "agent-readiness")
	w.Land("pipeline", []branviltest.File{{Path: ".guildbotics-ci.toml", Content: branviltest.RequiredPipeline("test")}}, runner)
	head := w.PushChange("feature", "feature.txt", "feature\n")
	p := agentResult[branvil.AgentPullCreated](t)(a.CreatePull(ctx, agentRepo, branvil.NewPull{Head: "feature", Title: "Freshness"})).View
	read := agentResult[*branvil.Readiness](t)
	assertReady := func(wantHead string, want branvil.HeadChecks) {
		t.Helper()
		ready := read(a.Readiness(ctx, p.URL, false, branvil.MaxAgentLogTail))
		if ready.Head != wantHead || ready.RequiredChecks() == nil || *ready.RequiredChecks() != want {
			t.Fatalf("readiness for %s, want %s: %+v", wantHead, want, ready)
		}
	}
	assertReady(head, branvil.HeadChecksRunning)
	finishOK(t, runner, runner.ClaimHead(head), "success")
	assertReady(head, branvil.HeadChecksPassed)
	advanced := w.PushChange("feature", "next.txt", "new head\n")
	assertReady(advanced, branvil.HeadChecksRunning)

	w.Want(200, "POST", w.PullPath(p.Number)+"/close", w.Rowan, nil)
	ready := read(a.Readiness(ctx, p.URL, false, branvil.MaxAgentLogTail))
	if ready.Head != advanced || ready.Conflicts != nil {
		t.Fatalf("closed PR readiness did not retain its head and omit conflicts: %+v", ready)
	}
	finishOK(t, runner, runner.ClaimHead(advanced), "success")
	assertReady(advanced, branvil.HeadChecksPassed)
}

func TestAgentOpenPullRequestsVisitsEveryPageInOrder(t *testing.T) {
	t.Parallel()
	w, a, _ := agentFixture(t)
	ctx := t.Context()
	const head = "contract-order"
	w.PushChange(head, "feature.txt", "feature\n")
	bases := []string{"main"}
	for i := range 100 {
		baseBranch := fmt.Sprintf("order-base-%d", i)
		w.Git("branch", baseBranch, "main")
		bases = append(bases, baseBranch)
	}
	w.PushTo(agentRepo, "refs/heads/order-base-*:refs/heads/order-base-*")
	create := agentResult[branvil.AgentPullCreated](t)
	want := make([]string, 0, len(bases))
	for _, baseBranch := range bases {
		p := create(a.CreatePull(ctx, agentRepo, branvil.NewPull{Head: head, Base: baseBranch, Title: "Order contract"}))
		want = append(want, p.Target.URL)
	}
	slices.Reverse(want)
	open := agentResult[[]string](t)
	if got := open(a.OpenPullRequests(ctx, agentRepo, head)); !slices.Equal(got, want) {
		t.Fatalf("open PRs in page order (%d of %d)\ngot: %v\nwant: %v", len(got), len(want), got, want)
	}
	if got := open(a.OpenPullRequests(ctx, agentRepo, "contract-absent-head")); len(got) != 0 {
		t.Fatalf("absent head returned open pulls: %v", got)
	}
}

func TestAgentReadsSuccessfulCIHistory(t *testing.T) {
	t.Parallel()
	w, a, _ := agentFixture(t)
	ctx := t.Context()
	r := branviltest.NewRunner(w, "history")
	pipeline := branviltest.Pipeline("test") + "paths=['f.txt']\n"
	main := w.Land("setup", []branviltest.File{{Path: ciPipelineFile, Content: pipeline}}, r)
	var source string
	heads := []string{}
	for _, body := range []string{"one", "two"} {
		head := w.PushChange("feature", "f.txt", body)
		heads = append(heads, head)
		if len(heads) == 1 {
			w.OpenPull("feature", []any{})
		}
		claim := r.ClaimHead(head)
		source = claim.S("attempt_id")
		if code, _ := r.Raw("POST", claim, "log", []byte("before\nlog tail")); code != 200 {
			t.Fatalf("log append status %d", code)
		}
		finishOK(t, r, claim, "success")
	}
	read := agentResult[branvil.ReadPage](t)
	params := jsontext.Value(`{"branch":"feature","job":"test","since":"2000-01-01T00:00:00Z","until":"2100-01-01T00:00:00Z","conclusion":"success","page_size":1}`)
	page := read(a.Read(ctx, branvil.CIAttempts, agentRepo, params, ""))
	if len(page.Items) != 1 || page.Continuation == nil {
		t.Fatalf("first page %+v", page)
	}
	x := decodeAgent[branvil.AttemptSummary](t, page.Items[0])
	if !slices.Contains(heads, x.SHA) || x.Job != "test" || x.Runner == nil || x.StartedAt == nil || x.FinishedAt == nil {
		t.Fatalf("attempt %+v", x)
	}
	page = read(a.Read(ctx, branvil.CIAttempts, agentRepo, params, *page.Continuation))
	if len(page.Items) != 1 || page.Continuation != nil || decodeAgent[branvil.AttemptSummary](t, page.Items[0]).SHA == x.SHA {
		t.Fatalf("second page %+v", page)
	}
	page = read(a.Read(ctx, branvil.CIJobLog, x.URL, jsontext.Value(`{"log_tail_bytes":8}`), ""))
	if log := decodeAgent[branvil.JobLogView](t, page.Items[0]); log.Log != "log tail" || !log.Truncated {
		t.Fatalf("log %+v", log)
	}
	bySHA := jsontext.Value(fmt.Sprintf(`{"sha":%q}`, strings.ToUpper(x.SHA)))
	page = read(a.Read(ctx, branvil.CIAttempts, agentRepo, bySHA, ""))
	if len(page.Items) != 1 || decodeAgent[branvil.AttemptSummary](t, page.Items[0]).URL != x.URL {
		t.Errorf("commit filter %+v", page)
	}
	page = read(a.Read(ctx, branvil.CIAttempts, agentRepo, jsontext.Value(`{"branch":"main"}`), ""))
	if len(page.Items) != 1 || decodeAgent[branvil.AttemptSummary](t, page.Items[0]).SHA != main {
		t.Errorf("main filter returned %d attempts or wrong commit", len(page.Items))
	}
	for _, sha := range []string{x.SHA[:8], strings.Repeat("z", 40), ""} {
		if _, err := a.Read(ctx, branvil.CIAttempts, agentRepo, jsontext.Value(fmt.Sprintf(`{"sha":%q}`, sha)), ""); !errors.Is(err, base.ErrServiceInvalidParameters) {
			t.Errorf("invalid SHA %q: %v", sha, err)
		}
	}
	for _, q := range []string{`{"job":"absent"}`, `{"until":"2000-01-01T00:00:00Z"}`, `{"conclusion":"failure"}`} {
		if got := read(a.Read(ctx, branvil.CIAttempts, agentRepo, jsontext.Value(q), "")); len(got.Items) != 0 {
			t.Fatalf("unexpected attempts for %s", q)
		}
	}
	reused := r.ClaimHead(w.PushChange("feature", "docs.md", "only docs"))
	if status, _ := r.Post(reused, "finish", map[string]any{
		"lease": reused.S("lease"), "conclusion": "success",
		"reused_from": source, "image_digest": branviltest.RunnerDigest,
	}); status != http.StatusOK {
		t.Fatalf("finish reuse: %d", status)
	}
	page = read(a.Read(ctx, branvil.CIAttempts, agentRepo, jsontext.Value(`{"branch":"feature","conclusion":"success"}`), ""))
	if len(page.Items) != 3 {
		t.Fatalf("successful attempts: %d", len(page.Items))
	}
	for _, item := range page.Items {
		row := decodeAgent[map[string]any](t, item)
		var want any
		if row["id"] == reused.S("attempt_id") {
			want = source
		}
		if got, ok := row["reused_from"]; !ok || got != want {
			t.Errorf("attempt %s reused_from=%v, want %v", row["id"], got, want)
		}
	}
	// Once main moves, the original commit is no longer a branch tip.
	w.Land("advance-main", []branviltest.File{{Path: "f.txt", Content: "main advanced"}}, r)
	history := jsontext.Value(fmt.Sprintf(`{"branch":"main","sha":%q}`, main))
	page = read(a.Read(ctx, branvil.CIAttempts, agentRepo, history, ""))
	if len(page.Items) != 1 || decodeAgent[branvil.AttemptSummary](t, page.Items[0]).SHA != main {
		t.Fatalf("missing former main attempt for %s", main)
	}
}

func TestAgentCannotReadCIOutsideWorkspace(t *testing.T) {
	w, _, _ := agentFixture(t)
	other := w.Service.Agent("other", "mira", "Mira", nil)
	defer other.Close()
	for resource, subject := range map[branvil.Resource]string{
		branvil.CIAttempts: agentRepo,
		branvil.CIJobLog:   w.URL + "/workspaces/" + strings.Replace(agentRepo, "/", "/repos/", 1) + "/jobs/att_01ARZ3NDEKTSV4RRFFQ69G5FAV",
	} {
		if _, err := other.Read(t.Context(), resource, subject, nil, ""); !errors.Is(err, base.ErrServiceOutOfScope) {
			t.Fatalf("%s: %v", resource, err)
		}
	}
}

func TestOnlyAuthorAndOwnerCanEditPublicPullText(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	path := openAutolandPull(w, "feature")
	pull := w.OK(path, w.Owner)
	text := &branvil.PublicPullText{Title: "External", Body: "Details"}
	patch := map[string]any{"public_text": text}
	status, out := w.Call("PATCH", path, w.Rowan, patch)
	branviltest.WantError(t, status, out, 403, "public_text_author", "other member")
	update := branvil.AgentPullUpdate{PublicText: text}
	_, err := w.Service.Agent(branviltest.WS, "rowan", "", nil).UpdatePull(t.Context(), pull.S("url"), update)
	requireAgentKey(t, err, "integrations.branvil.api.public_text_author")
	if w.OK(path, w.Owner).S("public_text", "title") != pull.S("public_text", "title") {
		t.Fatal("rejected change persisted")
	}
	if _, err = w.Service.Agent(branviltest.WS, "mira", "", nil).UpdatePull(t.Context(), pull.S("url"), update); err != nil {
		t.Fatal(err)
	}
	if w.OK(path, w.Owner).S("public_text", "title") != text.Title {
		t.Fatal("author change missing")
	}
	text.Title = "Owner edit"
	if w.Want(200, "PATCH", path, w.Owner, patch).S("public_text", "title") != text.Title {
		t.Fatal("owner change missing")
	}
}

func TestTicketDependencyDoesNotBypassLaterAuthorPullHold(t *testing.T) {
	t.Parallel()
	w, a, _ := agentFixture(t)
	ctx := t.Context()
	write := agentResult[branvil.Written[*branvil.TicketView]](t)
	ticket := write(a.CreateTicket(ctx, agentRepo, branvil.NewTicket{Title: "Waiting", Assignee: new("rowan"), Lane: new("in_progress")})).View
	dep := w.Ticket("Dependency").S("url")
	write(a.UpdateTicket(ctx, ticket.URL, branvil.AgentTicketUpdate{Patch: branvil.TicketPatch{AddBlockedBy: []string{dep}}}))
	w.PushChange("topic", "update", "change")
	pull := agentResult[branvil.AgentPullCreated](t)(a.CreatePull(ctx, agentRepo, branvil.NewPull{Head: "topic", Title: "Change", Tickets: []branvil.LinkInput{{URL: ticket.URL}}})).View
	at := agentResult[time.Time](t)(time.Parse(time.RFC3339Nano, ticket.Assignee.AssignedAt))
	write(a.UpdateTicket(ctx, dep, branvil.AgentTicketUpdate{Patch: branvil.TicketPatch{State: new("closed")}}))
	wait := branvil.RecordedRun{URL: ticket.URL, Kind: "ticket", Subject: ticket.URL, StartedAt: &at, Completed: true, Pending: base.ReasonBlocked}
	refresh := agentResult[*branvil.Task](t)
	history := branvil.NewRunHistory([]branvil.RecordedRun{wait})
	for _, h := range []branvil.RunHistory{history, history.WithInstruction(ticket.URL)} {
		if got := refresh(a.RefreshTicket(ctx, ticket.URL, h)); got == nil || got.TriggerReason != "dependencies_closed" || len(got.ContinuedPulls) != 1 || got.ContinuedPulls[0].URL != pull.URL {
			t.Errorf("expected dependency resume with its pull: %+v", got)
		}
	}
	later := at.Add(time.Millisecond)
	report := branvil.RecordedRun{URL: pull.URL, Kind: "tools/update-dependencies", StartedAt: &later, Completed: true}
	if got := refresh(a.RefreshTicket(ctx, ticket.URL, branvil.NewRunHistory([]branvil.RecordedRun{wait, report}))); got != nil {
		t.Errorf("ticket ignored resumed command's report: %+v", got)
	}
	failed := branvil.RecordedRun{URL: pull.URL, Kind: "ticket", StartedAt: &later, States: []branvil.RecordedState{{URL: pull.URL, Status: statusReason(t, base.WorkflowStatusFields{Reason: base.ReasonFailed, PersonID: "rowan"})}}}
	if got := refresh(a.RefreshTicket(ctx, ticket.URL, branvil.NewRunHistory([]branvil.RecordedRun{wait, failed}))); got != nil {
		t.Fatalf("ticket bypassed pull failure: %+v", got)
	}
}
