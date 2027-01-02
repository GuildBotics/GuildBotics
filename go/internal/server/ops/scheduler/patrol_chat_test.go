package scheduler

import (
	"context"
	"slices"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/ops/commands"
	"guildbotics/go/internal/wire"
)

// queuedChat holds one chat turn for the member and keeps how it settled.
type queuedChat struct {
	work    *ChatWork
	settled []*commands.Refusal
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
