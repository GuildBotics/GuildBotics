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

// While the code host cannot list or refresh tickets, the patrol waits
// without a failed run and the member still answers its chat; once the
// code host is back, the next patrol runs the ticket.
func TestPatrolOutagesDeferWithoutFailedRunsAndChatGoesOn(t *testing.T) {
	for _, phase := range []string{"candidates", "refresh"} {
		t.Run(phase, func(t *testing.T) {
			f := newPatrolFixture(t, branviltest.NewWorld(t, nil))
			ticket := f.ticket("Fix login").S("url")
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
	f.run.opts.Runner.Boundary = b
	url := f.ticket("change direction").S("url")
	f.cycle(t.Context(), succeeded, true, url)
	first := f.records()[0].RunID
	i := execution.Instruction{Owner: patrolPerson, Receiver: "rowan", Kind: "ticket", URL: url, Event: "event", Text: "change direction now", Thread: "T", Channel: "C", Service: "local"}
	if err := f.run.appendEvidence(observability.OpenRunStore(root), first, "work_instruction", []execution.Instruction{i}); err != nil {
		t.Fatal(err)
	}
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
	f.run.opts.Runner.Boundary = new(execution.Boundary)
	f.cycle(t.Context(), succeeded, true, f.ticket("seed").S("url"))
	root := f.run.opts.Setting.Workspace
	seed := f.records()[0].RunID
	blocker := w.Ticket("blocker").S("url")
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
}
