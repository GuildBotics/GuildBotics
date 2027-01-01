package scheduler

import (
	"context"
	"slices"
	"strings"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/integrations"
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
	if b == nil || m.tickets == nil || !r.settings.Routine || !slices.Contains(m.routines, TicketCommand) || now.Before(m.nextInstruction) {
		return deferred, false
	}
	root := r.opts.Setting.Workspace
	stops, err := b.Instructions.Stops(root, m.person)
	if err != nil {
		return m.selectionFailed(ctx, r, "routine", err), true
	}
	store := observability.OpenRunStore(root)
	if len(stops) > 0 {
		m.nextInstruction = now.Add(5 * time.Second)
	}
	for _, i := range stops {
		src := m.tickets
		if i.Kind != "ticket" {
			src = m.code
		}
		if src == nil {
			continue
		}
		stamp, _, _ := strings.Cut(i.Position, " ")
		at, err := time.Parse(time.RFC3339Nano, stamp)
		if err != nil {
			return m.selectionFailed(ctx, r, "routine", err), true
		}
		comment, err := src.OwnerResume(ctx, i.URL, i.Kind == "ticket", at)
		if err != nil {
			r.opts.Setting.Log.Warn("cannot read resume comments", "error", err)
			continue
		}
		if comment == nil {
			continue
		}
		created, err := time.Parse(time.RFC3339Nano, comment.CreatedAt)
		if err != nil {
			return m.selectionFailed(ctx, r, "routine", err), true
		}
		resume := execution.Instruction{SourceRun: i.SourceRun, Owner: i.Owner, Kind: i.Kind, URL: i.URL, Service: "branvil", Action: "resume", Event: comment.URL, Author: comment.Author, Position: integrations.MessagePosition(created, comment.ID), Text: comment.URL}
		if err := b.Instructions.Enqueue(root, []execution.Instruction{resume}, func(rows []execution.Instruction) error {
			return r.appendEvidence(store, i.SourceRun, "work_instruction", rows)
		}); err != nil {
			return m.selectionFailed(ctx, r, "routine", err), true
		}
	}
	pending, err := b.Instructions.Pending(root, m.person)
	if err != nil {
		r.opts.Setting.Log.Warn("cannot read instructions", "error", err)
		return deferred, false
	}
	if len(pending) == 0 {
		return deferred, false
	}
	m.nextInstruction = now.Add(5 * time.Second)

	records, err := store.MemberRecords(m.person)
	if err != nil {
		return m.selectionFailed(ctx, r, "routine", err), true
	}
	history := runhistory.Read(m.person, records)
	failedThreads := map[[3]string]bool{}
	for _, i := range pending {
		thread := [3]string{i.Service, i.Channel, i.Thread}
		if failedThreads[thread] || b.HasWork(i.Work(root)) {
			continue
		}
		var task *selectedTask
		reason := "closed"
		if !i.Closed && !i.SaveReport {
			task, reason, err = m.instructionTask(ctx, r, history, i)
			if err != nil {
				return m.selectionFailed(ctx, r, "routine", err), true
			}
		}
		if task == nil {
			marker := i
			marker.Text, marker.Parts = "", nil
			save := func(kind string) error {
				return r.appendEvidence(store, i.SourceRun, kind, []execution.Instruction{marker})
			}
			// Retire the input before posting. If chat is unavailable only the notice
			// is retried, even if the work reopens before the next poll.
			if reason == "closed" && !i.Closed && !i.SaveReport {
				if err := save("instruction_closed"); err != nil {
					return m.selectionFailed(ctx, r, "routine", err), true
				}
				i.Closed = true
				b.Instructions.UpdateNotice(i)
			}
			if i.Reported || i.Thread == "" {
				continue
			}
			if !i.SaveReport {
				chat, ok := r.opts.Chat.(threadReplies)
				if !ok {
					continue
				}
				if err := chat.ReplyInstruction(ctx, i, base.T(m.language, "cli.member.instruction_"+reason, "url", i.URL)); err != nil {
					r.opts.Setting.Log.Warn("cannot report pending instruction", "error", err)
					failedThreads[thread] = true
					continue
				}
			}
			err = save("instruction_reported")
			i.SaveReport, i.Reported = err != nil, err == nil
			b.Instructions.UpdateNotice(i)
			if err != nil {
				return m.selectionFailed(ctx, r, "routine", err), true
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
	pull := h.AwaitedPull(i.Kind, i.URL)
	if i.Kind == "ticket" || i.Kind == "ticket_mention" {
		view, err := m.tickets.TicketView(ctx, i.URL)
		if err != nil {
			return nil, "", err
		}
		switch {
		case view.State != "open":
			return nil, "closed", nil
		case view.Interactive || view.InteractiveAncestor != nil:
			return nil, "interactive", nil
		case i.Kind == "ticket" && (view.Assignee == nil || view.Assignee.Name != m.person):
			return nil, "owner", nil
		case i.Kind == "ticket" && view.Lane != "ready" && view.Lane != "in_progress":
			return nil, "lane", nil
		case slices.ContainsFunc(view.BlockedBy, func(t branvil.TicketRef) bool { return t.State == "open" }):
			return nil, "blocked", nil
		}
		task, err = m.tickets.RefreshTicket(ctx, i.URL, h.WithInstruction(i.URL))
		if err != nil || task == nil {
			return nil, "held", err
		}
	} else {
		pull = i.URL
	}
	if pull != "" {
		if m.code == nil {
			return nil, "held", nil
		}
		view, err := m.code.PullView(ctx, pull)
		if err != nil {
			return nil, "", err
		}
		if view.Merged || view.State != "open" {
			// An awaited pull can end while the ticket itself remains actionable.
			if task == nil {
				return nil, "closed", nil
			}
		} else {
			task, err = m.code.RefreshPullRequest(ctx, pull, h.WithInstruction(pull))
			if err != nil || task == nil || task.TriggerReason == "pull_request_review_limit" {
				return nil, "held", err
			}
		}
	}
	work, err := m.ticketWork(ctx, r.opts.Setting.Workspace, task)
	if err != nil {
		return nil, "", err
	}
	if work.kind != i.Kind || work.subject != i.URL {
		return nil, "owner", nil
	}
	if !m.allowed(r, TicketCommand, "routine") {
		return nil, "tool", nil
	}
	limited := work.kind == "ticket" && !task.Repair && task.Status == "ready"
	if limited {
		if reason, err := m.ticketWait(ctx, r, task.URL); err != nil || reason != "" {
			return nil, reason, err
		}
	}
	return &selectedTask{Task: task, work: work, limited: limited}, "", nil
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
				if i.Service == "member" || i.Thread == "" || i.Action == "pause" {
					continue
				}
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

type directInput struct {
	input    execution.Instruction
	admitted chan string
	expired  <-chan struct{}
	started  chan string
}

// Instruct returns when the admitted run has its input, before the guest finishes.
func (s *Service) Instruct(ctx context.Context, root string, i execution.Instruction) (string, string, error) {
	s.mu.Lock()
	r := s.current
	s.mu.Unlock()
	if r == nil || r.opts.Setting.Workspace != root || !r.settings.Routine {
		return "unavailable", "", nil
	}
	for _, m := range r.members {
		if m.person != i.Owner || m.tickets == nil || !slices.Contains(m.routines, TicketCommand) {
			continue
		}
		d := &directInput{input: i, admitted: make(chan string), expired: ctx.Done(), started: make(chan string, 1)}
		type rejection struct {
			reason string
			err    error
		}
		refused := make(chan rejection, 1)
		request := func(worker context.Context, available bool) {
			if !available || ctx.Err() != nil {
				refused <- rejection{"patrol_busy", nil}
				return
			}
			device, err := r.opts.Runner.Available(ctx, r.opts.Setting)
			if err != nil || r.opts.Host != nil && !r.opts.Host.MemberRunsEnabled() {
				refused <- rejection{"unavailable", nil}
				return
			}
			m.device = device
			records, err := observability.OpenRunStore(root).MemberRecords(i.Owner)
			if err != nil {
				refused <- rejection{"", err}
				return
			}
			task, reason, err := m.instructionTask(ctx, r, runhistory.Read(i.Owner, records), i)
			if err != nil || task == nil {
				refused <- rejection{reason, err}
				return
			}
			if ctx.Err() != nil {
				return
			}
			task.direct = d
			m.submit(worker, "routine", func(ctx context.Context) outcome {
				defer close(d.started)
				_, refusal := m.runTicket(ctx, r, task, "routine", wallTime(s.now().Local()), protocol.RunRequest{Command: TicketCommand, Person: &m.person})
				return m.disposition(ctx, r, TicketCommand, refusal)
			}, nil)
		}
		select {
		case m.requests <- request:
		case <-r.done:
			return "unavailable", "", nil
		case <-time.After(time.Second):
			return "patrol_busy", "", nil
		case <-ctx.Done():
			return "patrol_busy", "", nil
		}
		select {
		case res := <-refused:
			return res.reason, "", res.err
		case id := <-d.admitted:
			// The run now owns the input, even if recording it takes longer than the request.
			select {
			case started := <-d.started:
				if started == "" {
					return "held", "", nil
				}
				return "started", id, nil
			case <-ctx.Done():
				return "offered", id, nil
			}
		case <-d.started:
			return "held", "", nil
		case <-ctx.Done():
			return "patrol_busy", "", nil
		}
	}
	return "unavailable", "", nil
}
