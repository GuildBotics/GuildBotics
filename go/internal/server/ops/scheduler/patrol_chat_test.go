package scheduler

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/envtest"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/ops/commands"
	"guildbotics/go/internal/server/ops/execution"
	"guildbotics/go/internal/wire"
)

// queuedChat holds one chat turn for the member and keeps how it settled.
type queuedChat struct {
	work    *ChatWork
	settled []*commands.Refusal
	replies []string
}

func (c *queuedChat) ReplyInstruction(_ context.Context, i execution.Instruction, text string) error {
	c.replies = append(c.replies, i.Receiver+"/"+i.Channel+"/"+i.Thread+" "+text)
	return nil
}

func (c *queuedChat) Next(context.Context, string) (*ChatWork, error) {
	work := c.work
	c.work = nil
	return work, nil
}

func (*queuedChat) Receive(context.Context, string) error { return nil }
func (*queuedChat) Status(map[string]any)                 {}

func queueChatTurn(f *patrolFixture) *queuedChat {
	person := patrolPerson
	const command = "workflows/chat_conversation_workflow"
	chat := &queuedChat{}
	chat.work = &ChatWork{Request: protocol.RunRequest{Command: command, Person: &person}, EventIDs: []string{"C1:M1"},
		Settle: func(_ context.Context, refusal *commands.Refusal) error {
			chat.settled = append(chat.settled, refusal)
			return nil
		},
		Work: commands.Work{RunID: "0123456789abcdef0123456789abcdef", Kind: "chat", Subject: "M1",
			Identity: observability.WorkIdentity{"service": "local", "channel_id": "C1", "thread_id": "M1", "event_id": "C1:M1"},
			Invocation: &wire.CommandRequestJsonInvocation{Command: command, PersonID: person, Source: "event_queue", TriggerType: "chat",
				Work: &wire.CommandRequestJsonInvocationWork{Kind: "chat", Identity: "local:local-mira:C1:M1",
					Chat: &wire.CommandRequestJsonInvocationWorkChat{Service: "local", ChannelID: "C1", ThreadID: "M1", EventID: "C1:M1", SelfUserID: "local-mira"}}}}}
	f.run.settings.EventQueue = true
	f.run.opts.Chat = chat
	return chat
}

func TestChatDefersAnUnrecoveredRunWithoutAnActiveThreadClaim(t *testing.T) {
	f := newPatrolFixture(t, branviltest.NewWorld(t, nil))
	f.run.settings.Routine = false
	chat := queueChatTurn(f)
	s := f.run.opts.Setting
	if err := base.NewSharedWrites(s.IdentityRoot, s.Workspace).Transaction(func(w *base.Writer) error {
		_, err := observability.OpenRunStore(s.Workspace).Start(w, observability.RunRecord{
			RunID: chat.work.Work.RunID, WorkKind: "chat", WorkIdentity: chat.work.Work.Identity,
			MemberID: patrolPerson, DeviceID: "device", Source: "event_queue", ExecutionMode: observability.Autonomous,
			Status: observability.Running, StartedAt: base.FormatRFC3339(f.now),
		}, observability.Redactor{})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f.member.cycle(t.Context(), f.run, false, f.now)
	if len(chat.settled) != 1 || chat.settled[0] == nil || chat.settled[0].Code != "execution_deferred" {
		t.Fatalf("chat must schedule a retry: %v", chat.settled)
	}
}

// While the code host cannot list or refresh tickets, the patrol waits
// without a failed run and the member still answers its chat; once the
// code host is back, the next patrol runs the ticket.
func TestPatrolOutagesDeferWithoutFailedRunsAndChatGoesOn(t *testing.T) {
	for _, phase := range []string{"candidates", "refresh"} {
		t.Run(phase, func(t *testing.T) {
			f := newPatrolFixture(t, branviltest.NewWorld(t, nil))
			ticket := f.ticket("Fix login").S("url")
			chat := queueChatTurn(f)
			f.faults.Fail(phase, base.ErrServiceUnavailable)
			for range 4 {
				for range 2 {
					if got := f.member.cycle(t.Context(), f.run, false, f.now); got == failed {
						t.Fatalf("cycle during the outage: %v", got)
					}
				}
				f.now = f.now.Add(time.Minute)
			}
			if len(chat.settled) != 1 || chat.settled[0] != nil || len(f.calls) != 0 {
				t.Fatalf("chat settled %v, tickets %v", chat.settled, f.calls)
			}
			f.faults.Clear()
			for minute := 0; minute < 60 && len(f.calls) == 0; minute++ {
				f.member.cycle(t.Context(), f.run, false, f.now)
				f.now = f.now.Add(time.Minute)
			}
			records := f.records()
			if !slices.Equal(f.calls, []string{ticket}) || len(records) != 2 {
				t.Fatalf("tickets %v, runs %v", f.calls, records)
			}
			for _, record := range records {
				if record.Status != observability.Succeeded {
					t.Fatalf("run %+v", record)
				}
			}
		})
	}
}

func TestPatrolResumesWorkOnceWithOriginalChatInput(t *testing.T) {
	f := newPatrolFixture(t, branviltest.NewWorld(t, nil))
	root := f.run.opts.Setting.Workspace
	b := new(execution.Boundary)
	url := f.ticket("change direction").S("url")
	f.cycle(t.Context(), succeeded, true, url)
	first := f.records()[0].RunID
	i := execution.Instruction{Owner: patrolPerson, Receiver: "rowan", Kind: "ticket", URL: url, Event: "event", Text: "change direction now", Thread: "T", Channel: "C", Service: "local"}
	if err := f.run.appendEvidence(observability.OpenRunStore(root), first, "work_instruction", []execution.Instruction{i}); err != nil {
		t.Fatal(err)
	}
	f.run.opts.Runner.Boundary = b
	// Another run has the item, but its provider has already stopped.
	b.Claim("ending", i.Work(root))
	f.member.cycle(t.Context(), f.run, false, f.now)
	b.Release("ending")
	if len(f.calls) != 1 {
		t.Fatal(f.calls)
	}
	f.run.opts.Runner.Guest = func(context.Context) (environment.Guest, error) {
		return envtest.Guest(func(ctx context.Context, entry environment.Entry) (wire.CommandReplyJson, error) {
			req, err := envtest.Request(entry)
			if err != nil {
				return wire.CommandReplyJson{}, err
			}
			var got []execution.Instruction
			if req.Invocation == nil || req.Invocation.RunID == first || base.DecodeJSON(req.Invocation.Payload["chat_instructions"], &got) != nil || len(got) != 1 || got[0].Text != i.Text || got[0].Key() != i.Key() {
				t.Errorf("instruction missing or changed: %v", got)
			}
			return f.runGuest(ctx, entry)
		}), nil
	}
	for range 2 {
		f.now = f.now.Add(time.Minute)
		f.member.cycle(t.Context(), f.run, false, f.now)
	}
	if !slices.Equal(f.calls, []string{url, url}) {
		t.Fatal(f.calls)
	}
	var restored execution.Instructions
	if pending, err := restored.Pending(root, patrolPerson); err != nil || len(pending) != 0 {
		t.Fatal(pending, err)
	}
}

func TestPatrolKeepsIneligibleInstructionsAndReportsWhy(t *testing.T) {
	w := branviltest.NewWorld(t, nil)
	f := newPatrolFixture(t, w)
	chat := &queuedChat{}
	f.run.opts.Chat = chat
	f.cycle(t.Context(), succeeded, true, f.ticket("seed").S("url"))
	f.run.opts.Runner.Boundary = new(execution.Boundary)
	root := f.run.opts.Setting.Workspace
	seed := f.records()[0].RunID
	blocker := w.Ticket("blocker").S("url")
	var laneKey string
	var batch []execution.Instruction
	for reason, fields := range map[string]map[string]any{
		"interactive": {"interactive": true, "lane": "ready"},
		"blocked":     {"lane": "ready", "blocked_by": []string{blocker}},
		"lane":        {"lane": "new"},
		"limit":       {"lane": "ready"},
	} {
		fields["assignee"] = patrolPerson
		fields["title"] = reason
		ticket := w.Want(201, "POST", w.RepoPath()+"/tickets", w.Owner, fields)
		if reason == "lane" {
			laneKey = ticket.S("key")
		}
		batch = append(batch, execution.Instruction{Owner: patrolPerson, Receiver: "rowan", Kind: "ticket", URL: ticket.S("url"), Channel: "C", Thread: "T", Event: reason, Service: "local"})
	}
	f.run.settings.TicketLimit = 1
	if err := f.run.appendEvidence(observability.OpenRunStore(root), seed, "work_instruction", batch); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		f.member.cycle(t.Context(), f.run, false, f.now)
		f.now = f.now.Add(time.Minute)
	}
	if len(f.calls) != 1 || len(chat.replies) != len(batch) {
		t.Fatal(f.calls, chat.replies)
	}
	for _, i := range batch {
		want := "rowan/C/T " + base.T("en", "cli.member.instruction_"+i.Event, "url", i.URL)
		if !strings.Contains(want, i.URL) || !slices.Contains(chat.replies, want) {
			t.Fatal(want, chat.replies)
		}
	}

	w.Want(200, "PATCH", w.RepoPath()+"/tickets/"+laneKey, w.Owner, map[string]any{"state": "closed"})
	w.PushChange("finished", "readme", "change")
	pull := w.OpenPull("finished", nil)
	w.Want(200, "POST", w.RepoPath()+"/pulls/1/close", w.Mira, map[string]any{})
	closed := execution.Instruction{Owner: patrolPerson, Receiver: "rowan", Kind: "pull_request", URL: pull.S("url"), Channel: "C", Thread: "T", Event: "closed", Service: "local"}
	if err := f.run.appendEvidence(observability.OpenRunStore(root), seed, "work_instruction", []execution.Instruction{closed}); err != nil {
		t.Fatal(err)
	}
	// The closed pull must stop accepting input even if chat is unavailable.
	f.run.opts.Chat = nil
	for attempt := range 3 {
		f.run.opts.Runner.Boundary = new(execution.Boundary)
		f.member = &member{person: patrolPerson, language: "en", tickets: f.faults, code: f.faults, routines: []string{TicketCommand}, attempted: map[string]bool{}}
		f.member.cycle(t.Context(), f.run, false, f.now)
		f.now = f.now.Add(time.Minute)
		if attempt == 0 {
			if got := f.run.opts.Runner.Boundary.Instructions.Take(closed.Work(root)); len(got) != 0 {
				t.Fatal("closed pull still accepts input", got)
			}
			f.run.opts.Chat = chat
			continue
		}
		if len(chat.replies) != len(batch)+1 || chat.replies[len(batch)] != "rowan/C/T "+base.T("en", "cli.member.instruction_closed", "url", closed.URL) {
			t.Fatal(chat.replies)
		}
		var restored execution.Instructions
		pending, err := restored.Pending(root, patrolPerson)
		if err != nil || len(pending) != 3 || slices.ContainsFunc(pending, func(i execution.Instruction) bool { return i.Event == "lane" || i.Event == "closed" }) {
			t.Fatal(pending, err)
		}
	}
}

func TestMentionInstructionStartsNothingUnderTheTicketLimit(t *testing.T) {
	w := branviltest.NewWorld(t, nil)
	f := newPatrolFixture(t, w)
	chat := &queuedChat{}
	f.run.opts.Chat = chat
	f.run.settings.TicketLimit = 1
	f.cycle(t.Context(), succeeded, true, f.ticket("At work").S("url"))
	f.run.opts.Runner.Boundary = new(execution.Boundary)
	mention := w.Want(201, "POST", w.RepoPath()+"/tickets", w.Owner,
		map[string]any{"title": "Asks", "body": "ask @mira", "assignee": "rowan", "lane": "ready"})
	i := execution.Instruction{Owner: patrolPerson, Receiver: "rowan", Kind: "ticket_mention", URL: mention.S("url"),
		Channel: "C", Thread: "T", Event: "event", Text: "answer now", Service: "local"}
	if err := f.run.appendEvidence(observability.OpenRunStore(f.run.opts.Setting.Workspace), f.records()[0].RunID, "work_instruction", []execution.Instruction{i}); err != nil {
		t.Fatal(err)
	}
	f.member.cycle(t.Context(), f.run, false, f.now)
	if len(f.calls) != 2 || f.calls[1] != i.URL || len(chat.replies) != 0 {
		t.Fatal(f.calls, chat.replies)
	}
	if got := w.Want(200, "GET", w.RepoPath()+"/tickets/"+mention.S("key"), w.Owner, nil).S("lane"); got != "ready" {
		t.Fatal(got)
	}
}

func (f *patrolFixture) awaitPull(head, url, kind, subject string, record observability.RunRecord) {
	t := f.t
	t.Helper()
	s := f.run.opts.Setting
	store := observability.OpenRunStore(s.Workspace)
	writes := base.NewSharedWrites(s.IdentityRoot, s.Workspace)
	prior := record.RunID
	now := base.FormatRFC3339(f.now.Add(-time.Minute))
	wait, err := base.NewWorkflowStatus(base.WorkflowStatusFields{Reason: base.ReasonAwaitingChecks, PersonID: patrolPerson, RunID: prior, Head: head, WorkKind: kind, WorkIdentity: subject})
	if err != nil {
		t.Fatal(err)
	}
	if err := writes.Transaction(func(writer *base.Writer) error {
		record.MemberID, record.StartedAt, record.DeviceID = patrolPerson, now, "test"
		record.ExecutionMode, record.Status = observability.Autonomous, observability.Running
		_, err := store.Start(writer, record, observability.Redactor{})
		if err != nil {
			return err
		}
		_, err = store.RecordCompletion(writer, prior, observability.RunCompletion{MemberID: patrolPerson, Now: now, Summary: "opened PR", Result: observability.RunResult{SubjectType: record.WorkKind, SubjectID: record.WorkIdentity["thread_id"], Status: observability.AwaitingChecks}}, observability.Redactor{})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.run.appendEvidence(store, prior, "checks_awaited", map[string]any{"target": map[string]any{"url": url}, "meta": wait.Payload()}); err != nil {
		t.Fatal(err)
	}
}

func TestCommandFeedbackReservesAuthorWork(t *testing.T) {
	w := branviltest.NewWorld(t, nil)
	f := newPatrolFixture(t, w)
	head := w.PushChange("topic", "file", "change")
	url := w.OpenPull("topic", nil).S("url")
	b := new(execution.Boundary)
	f.run.opts.Runner.Boundary = b
	const command = "tools/update-dependencies"
	const prior = "command-origin"
	f.awaitPull(head, url, command, prior, observability.RunRecord{RunID: prior, WorkKind: command, WorkIdentity: observability.WorkIdentity{"run_id": prior}})
	w.Want(201, "POST", w.RepoPath()+"/pulls/1/reviews", w.Rowan, map[string]any{"verdict": "approve", "commit": head, "body": "looks good"})
	root := f.run.opts.Setting.Workspace
	author := execution.Item(root, patrolPerson, "pull_request", url)
	original := execution.Item(root, patrolPerson, command, prior)
	f.guest = func(facts wire.CommandFactsJson) error {
		if !b.Owns(facts.RunID, original) || !b.Owns(facts.RunID, author) {
			t.Error("resumed command must own both work items")
		}
		if _, ok := b.Claim("interactive", author); ok {
			t.Error("concurrent write admitted")
		}
		return nil
	}
	b.Claim("another", author)
	f.member.cycle(t.Context(), f.run, false, f.now)
	if len(f.calls) != 0 || len(f.records()) != 1 {
		t.Fatal("started while author work was busy")
	}
	b.Release("another")
	f.now = f.now.Add(time.Minute)
	f.cycle(t.Context(), succeeded, true, prior)
	if b.HasWork(author) || b.HasWork(original) {
		t.Error("work still held after completion")
	}
}

func TestCommandFeedbackWaitsForPatrolledDependencyWithoutNotifying(t *testing.T) {
	w := branviltest.NewWorld(t, nil)
	f := newPatrolFixture(t, w)
	f.run.members = []*member{f.member}
	dep := f.ticket("Dependency")
	item := w.Want(201, "POST", w.RepoPath()+"/tickets", w.Owner, map[string]any{
		"title": "Waiting", "assignee": patrolPerson, "lane": "in_progress",
	})
	w.Want(200, "PATCH", w.RepoPath()+"/tickets/"+item.S("key"), w.Owner, map[string]any{"add_blocked_by": []string{dep.S("url")}})
	head := w.PushChange("topic", "file", "change")
	url := w.OpenPull("topic", []any{map[string]any{"url": item.S("url"), "closes": false}}).S("url")
	const command, prior = "tools/update-dependencies", "command-origin"
	f.awaitPull(head, url, command, prior, observability.RunRecord{RunID: prior, WorkKind: command, WorkIdentity: observability.WorkIdentity{"run_id": prior}})
	w.Want(201, "POST", w.PullPath(1)+"/comments", w.Rowan, map[string]any{"body": "Please check."})
	f.status = observability.Blocked
	var id string
	f.guest = func(facts wire.CommandFactsJson) error { id = facts.RunID; return nil }
	f.cycle(t.Context(), succeeded, false, prior)
	setting := f.run.opts.Setting
	event, err := setting.Recorder.Diagnostics(setting.Workspace).Event(id, "work_stop.suppressed")
	if err != nil || event == nil {
		t.Fatalf("suppression %v: %v", event, err)
	}
}

// Both a completed head and a new instruction can wake the same chat-created PR.
func TestChatInstructionAndFinishedChecksResumeOnePull(t *testing.T) {
	w := branviltest.NewWorld(t, nil)
	f := newPatrolFixture(t, w)
	head := w.PushChange("topic", "file", "change")
	url := w.OpenPull("topic", nil).S("url")
	chat := &queuedChat{}
	f.run.opts.Chat = chat
	f.run.opts.Runner.Boundary = new(execution.Boundary)
	s := f.run.opts.Setting
	store := observability.OpenRunStore(s.Workspace)
	writes := base.NewSharedWrites(s.IdentityRoot, s.Workspace)
	const prior = "chat-origin"
	f.awaitPull(head, url, "pull_request", url, observability.RunRecord{RunID: prior, WorkKind: "chat", WorkIdentity: observability.WorkIdentity{"service": "local", "channel_id": "C", "thread_id": "T"}})
	input := execution.Instruction{Owner: patrolPerson, Receiver: patrolPerson, Kind: "pull_request", URL: url, Event: "next", Text: "adjust order", Thread: "T", Channel: "C", Service: "local"}
	stop := input
	stop.Action, stop.Event, stop.Position = "pause", "stop", "2020-01-01T00:00:00.000000Z 1"
	input.Position = "2020-01-01T00:01:00.000000Z 2"
	if err := f.run.appendEvidence(store, prior, "work_instruction", []execution.Instruction{stop, input}); err != nil {
		t.Fatal(err)
	}
	w.Want(201, "POST", w.RepoPath()+"/pulls/1/reviews", w.Rowan, map[string]any{"verdict": "request_changes", "commit": head, "body": "adjust order"})
	for _, author := range []string{w.Rowan, w.Owner} {
		w.Want(201, "POST", w.RepoPath()+"/pulls/1/comments", author, map[string]any{"body": "/resume"})
		if author == w.Rowan {
			f.member.cycle(t.Context(), f.run, false, f.now)
			f.now = f.now.Add(time.Minute)
			if len(f.calls) != 0 || len(f.records()) != 1 {
				t.Fatal("paused checks resumed", f.calls)
			}
		}
	}
	f.run.opts.Runner.Guest = func(context.Context) (environment.Guest, error) {
		return envtest.Guest(func(ctx context.Context, entry environment.Entry) (wire.CommandReplyJson, error) {
			req, err := envtest.Request(entry)
			if err != nil || req.Name != TicketCommand {
				return wire.CommandReplyJson{}, err
			}
			inv := req.Invocation
			if inv == nil || inv.Work.Kind != "pull_request" || inv.Work.Identity != url || inv.RunID == prior || string(inv.Payload["awaited_run_id"]) != `"chat-origin"` || !strings.Contains(string(inv.Payload["chat_instructions"]), input.Text) || strings.Contains(string(inv.Payload["chat_instructions"]), `"action":"pause"`) {
				t.Errorf("wrong continuation: %+v", inv)
			}
			f.calls = append(f.calls, inv.RunID)
			return wire.CommandReplyJson{}, writes.Transaction(func(writer *base.Writer) error {
				_, err := store.RecordCompletion(writer, inv.RunID, observability.RunCompletion{MemberID: patrolPerson, Now: base.FormatRFC3339(f.now), Summary: "changed", Result: observability.RunResult{SubjectType: "pull_request", SubjectID: url, SubjectURL: url, Status: observability.Done}}, observability.Redactor{})
				return err
			})
		}), nil
	}
	for range 2 {
		f.member.cycle(t.Context(), f.run, false, f.now)
		f.now = f.now.Add(time.Minute)
	}
	if len(f.calls) != 1 || !slices.Equal(chat.replies, []string{patrolPerson + "/C/T changed"}) {
		t.Fatal(f.calls, chat.replies)
	}
}

func TestTicketPauseCoversAuthorFeedbackOnLinkedPull(t *testing.T) {
	w := branviltest.NewWorld(t, nil)
	f := newPatrolFixture(t, w)
	url := f.ticket("linked").S("url")
	f.cycle(t.Context(), succeeded, true, url)
	w.PushChange("linked", "file", "change")
	w.OpenPull("linked", []any{map[string]any{"url": url, "closes": true}})
	root := f.run.opts.Setting.Workspace
	stop := execution.Instruction{Owner: patrolPerson, Kind: "ticket", URL: url, Action: "pause", Event: "stop", Position: "2020-01-01T00:00:00.000000Z 1"}
	if err := f.run.appendEvidence(observability.OpenRunStore(root), f.records()[0].RunID, "work_instruction", []execution.Instruction{stop}); err != nil {
		t.Fatal(err)
	}
	f.run.opts.Runner.Boundary = new(execution.Boundary)
	w.Want(201, "POST", w.RepoPath()+"/pulls/1/comments", w.Rowan, map[string]any{"body": "Please revise"})
	f.member.cycle(t.Context(), f.run, false, f.now)
	if len(f.records()) != 1 {
		t.Fatal("feedback resumed a paused ticket", f.calls)
	}
	w.Want(201, "POST", w.RepoPath()+"/pulls/1/comments", w.Owner, map[string]any{"body": "/resume"})
	f.now = f.now.Add(time.Minute)
	f.member.cycle(t.Context(), f.run, false, f.now)
	if !slices.Equal(f.calls, []string{url, url}) {
		t.Fatal(f.calls)
	}
}
