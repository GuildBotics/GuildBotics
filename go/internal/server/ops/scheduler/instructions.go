package scheduler

import (
	"context"

	"slices"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/ops/execution"
	"guildbotics/go/internal/server/runhistory"
)

type threadReplies interface {
	ReplyInstruction(context.Context, execution.Instruction, string) error
}

func (m *member) instructions(ctx context.Context, r *running, now time.Time) (outcome, bool) {
	b := r.opts.Runner.Boundary
	if b == nil || m.tickets == nil || now.Before(m.nextInstruction) {
		return deferred, false
	}
	root := r.opts.Setting.Workspace
	pending, err := b.Instructions.Pending(root, m.person)
	if err != nil {
		r.opts.Setting.Log.Warn("cannot read instructions", "error", err)
		return deferred, false
	}
	if len(pending) == 0 {
		return deferred, false
	}
	m.nextInstruction = now.Add(5 * time.Second)
	store := observability.OpenRunStore(root)
	if !r.settings.Routine || !slices.Contains(m.routines, TicketCommand) {
		return deferred, false
	}
	records, err := store.MemberRecords(m.person)
	if err != nil {
		return m.selectionFailed(ctx, r, "routine", err), true
	}
	history := runhistory.Read(m.person, records)
	for _, i := range pending {
		if b.HasWork(i.Work(root)) {
			continue
		}
		task, reason, err := m.instructionTask(ctx, r, history, i)
		if err != nil {
			return m.selectionFailed(ctx, r, "routine", err), true
		}
		if task == nil {
			if chat, ok := r.opts.Chat.(threadReplies); ok && !m.notified[i.Key()] {
				if err := chat.ReplyInstruction(ctx, i, base.T(m.language, "cli.member.instruction_"+reason, "url", i.URL)); err != nil {
					r.opts.Setting.Log.Warn("cannot report pending instruction", "error", err)
				} else {
					if m.notified == nil {
						m.notified = map[[7]string]bool{}
					}
					m.notified[i.Key()] = true
				}
			}
			continue
		}
		return m.submit(ctx, "routine", func(ctx context.Context) outcome {
			_, refusal := m.runTicket(ctx, r, task, "routine", now, protocol.RunRequest{Command: TicketCommand, Person: &m.person})
			return m.disposition(ctx, r, TicketCommand, refusal)
		}, nil), true
	}
	return deferred, false
}

func (m *member) instructionTask(ctx context.Context, r *running, h branvil.RunHistory, i execution.Instruction) (*selectedTask, string, error) {
	var task *branvil.Task
	var err error
	pull := h.AwaitedPull(i.Kind, i.URL)
	if i.Kind == "ticket" || i.Kind == "ticket_mention" {
		view, err := m.tickets.TicketView(ctx, i.URL)
		if err != nil {
			return nil, "", err
		}
		switch {
		case view.Interactive || view.InteractiveAncestor != nil:
			return nil, "interactive", nil
		case i.Kind == "ticket" && (view.Assignee == nil || view.Assignee.Name != m.person):
			return nil, "owner", nil
		case view.State != "open" || i.Kind == "ticket" && view.Lane != "ready" && view.Lane != "in_progress":
			return nil, "lane", nil
		case slices.ContainsFunc(view.BlockedBy, func(t branvil.TicketRef) bool { return t.State == "open" }):
			return nil, "blocked", nil
		}
		task, err = m.tickets.RefreshTicket(ctx, i.URL, h.WithInstruction(i.URL))
		if err != nil || task == nil {
			return nil, "held", err
		}
		if !task.Repair && task.Status == "ready" {
			count, err := m.tickets.InProgressTicketCount(ctx)
			if err != nil || count >= int(r.settings.TicketLimit) {
				return nil, "limit", err
			}
		}
	} else {
		pull = i.URL
	}
	if pull != "" {
		if m.code == nil {
			return nil, "held", nil
		}
		task, err = m.code.RefreshPullRequest(ctx, pull, h.WithInstruction(pull))
		if err != nil || task == nil || task.TriggerReason == "pull_request_review_limit" {
			return nil, "held", err
		}
	}
	work := m.ticketWork(ctx, task)
	if work.kind != i.Kind || work.subject != i.URL {
		return nil, "owner", nil
	}
	return &selectedTask{task, work}, "", nil
}

// Pending replies follow the work across checks waits, independently of
// whether the instruction itself has already reached the provider.
func (r *running) pendingReplies(record *observability.RunRecord) map[[2]string]execution.Instruction {
	threads := map[[2]string]execution.Instruction{}
	var replied [][2]string
	for _, item := range record.ProviderEvidence {
		e, _ := item.(map[string]any)
		switch e["type"] {
		case "instruction_delivered", "instruction_replies":
			batch, err := execution.ReadInstructions(e["payload"])
			if err != nil {
				r.opts.Setting.Log.Warn("cannot read reply destinations", "error", err)
				continue
			}
			for _, i := range batch {
				i.Text, i.Parts = "", nil
				threads[[2]string{i.Channel, i.Thread}] = i
			}
		case "chat_reply":
			p, _ := e["payload"].(map[string]any)
			channel, _ := p["channel_id"].(string)
			thread, _ := p["thread_id"].(string)
			replied = append(replied, [2]string{channel, thread})
		}
	}

	for _, thread := range replied {
		delete(threads, thread)
	}
	if record.WorkKind == "chat" && record.Result != nil && record.Result.Status == observability.AwaitingChecks {
		identity := record.WorkIdentity
		channel, thread := identity["channel_id"], identity["thread_id"]
		if channel != "" && thread != "" {
			threads[[2]string{channel, thread}] = execution.Instruction{Receiver: record.MemberID, Service: identity["service"], Channel: channel, Thread: thread}
		}
	}
	return threads
}

func (r *running) replyInstructions(ctx context.Context, record *observability.RunRecord) {
	chat, ok := r.opts.Chat.(threadReplies)
	if !ok || record.SafeSummary == "" || record.Result.Status == observability.AwaitingChecks {
		return
	}
	for _, i := range r.pendingReplies(record) {
		if err := chat.ReplyInstruction(ctx, i, record.SafeSummary); err != nil {
			r.opts.Setting.Log.Warn("cannot relay instruction result", "error", err)
		}
	}
}
