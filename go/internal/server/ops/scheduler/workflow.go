package scheduler

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/ops/commands"
	"guildbotics/go/internal/server/ops/execution"
	"guildbotics/go/internal/wire"
)

type ticketWork struct {
	kind, target, subject, pullURL string
	additional                     []execution.Reservation
}

func (m *member) ticketWork(ctx context.Context, workspace string, task *branvil.Task) (ticketWork, error) {
	kind, target, subject := "ticket", "ticket", task.URL
	pullURL := ""
	if task.PullRequestURL != nil {
		kind, target, pullURL = "pull_request_review", "pull_request", *task.PullRequestURL
		if task.TriggerReason == "pull_request_feedback" || task.Resumes != nil {
			pr, err := m.code.PullView(ctx, pullURL)
			if err != nil {
				return ticketWork{}, err
			}
			kind, subject, err = execution.PullWork(ctx, m.code, m.tickets, pullURL, pr.Author)
			if err != nil {
				return ticketWork{}, err
			}
		}
	} else if task.TriggerReason == "issue_mention" && (task.Assignee == nil || *task.Assignee != m.person) {
		kind = "ticket_mention"
	}
	var additional []execution.Reservation
	if awaited := task.Resumes; awaited != nil {
		if kind != awaited.WorkKind || subject != awaited.WorkIdentity {
			additional = append(additional, execution.Reservation{Key: execution.Item(workspace, m.person, kind, subject)})
		}
		kind, subject = awaited.WorkKind, awaited.WorkIdentity
	}
	for _, pull := range task.ContinuedPulls {
		// A pull can close while its work still runs, and a pause left on a
		// closed pull would stop the ticket for good.
		additional = append(additional, execution.Reservation{
			Key: execution.Item(workspace, m.person, "pull_request", pull.URL), IgnorePause: pull.State != "open"})
	}
	return ticketWork{kind, target, subject, pullURL, additional}, nil
}

func (m *member) runTicket(ctx context.Context, r *running, selection *selectedTask, source string, at time.Time, request protocol.RunRequest) (commands.Ran, *commands.Refusal) {
	start, refusal := m.prepareTicket(ctx, r, selection, source, at, request)
	if refusal != nil {
		return commands.Ran{}, refusal
	}
	return start.Run(ctx)
}

func (m *member) prepareTicket(ctx context.Context, r *running, selection *selectedTask, source string, at time.Time, request protocol.RunRequest) (*commands.Started, *commands.Refusal) {
	task, selected := selection.Task, selection.work
	kind, target, subject, pullURL := selected.kind, selected.target, selected.subject, selected.pullURL
	store := observability.OpenRunStore(r.opts.Setting.Workspace)
	awaitedID, summary := "", ""
	var replies []execution.Instruction
	if awaited := task.Resumes; awaited != nil {
		awaitedID = awaited.RunID
		record, err := store.Read(awaitedID)
		if err != nil {
			r.opts.Setting.Log.Warn("cannot read awaited run", "error", err)
		}
		if record != nil {
			summary = record.SafeSummary
			for _, thread := range r.pendingReplies(record) {
				replies = append(replies, thread)
			}
		}
	}
	payload := wire.WorkflowInvocationPayload{}
	for key, raw := range map[string]any{
		"task": task, "ticket_url": task.URL, "pull_request_url": pullURL, "trigger_reason": task.TriggerReason,
		"awaited_run_id": awaitedID, "awaited_summary": summary, "max_completion_attempts": max(1, r.opts.AttemptLimit),
	} {
		value, err := json.Marshal(raw)
		if err != nil {
			return nil, commands.Defect(r.opts.Setting.Log, err, "RuntimeError")
		}
		payload[key] = jsontext.Value(value)
	}
	slot := m.slot(source, TicketCommand, at)
	slot["ticket_url"], slot["trigger_reason"] = task.URL, task.TriggerReason
	if pullURL != "" {
		slot["pull_request_url"] = pullURL
	}
	invocation := &wire.CommandRequestJsonInvocation{
		Command: TicketCommand, PersonID: m.person, Payload: payload, Source: wire.WorkflowInvocationSource(source),
		TriggerType: wire.WorkflowInvocationTriggerTypeTicket, Work: &wire.CommandRequestJsonInvocationWork{Kind: kind, Identity: subject},
	}
	key := execution.Item(r.opts.Setting.Workspace, m.person, kind, subject)
	var initial []execution.Instruction
	var settled sync.Once
	settle := func(accepted bool) {
		settled.Do(func() {
			if len(initial) == 0 {
				return
			}
			if accepted {
				if err := r.appendEvidence(store, invocation.RunID, "instruction_delivered", execution.InstructionEvidence(initial)); err != nil {
					r.opts.Setting.Log.Warn("cannot acknowledge initial instructions", "error", err)
					accepted = false
				}
			}
			r.opts.Runner.Boundary.Instructions.Finish(key, invocation.RunID, initial, accepted)
		})
	}
	before := func(ctx context.Context) error {
		if d := selection.direct; d != nil {
			select {
			case d.admitted <- invocation.RunID:
			case <-d.expired:
				return context.Canceled
			}
		}
		if kind != "ticket_mention" && task.Status == "ready" && task.ID != "" {
			if err := m.startTicket(ctx, r, selection); err != nil {
				return err
			}
		}
		if len(replies) > 0 {
			if err := r.appendEvidence(store, invocation.RunID, "instruction_replies", replies); err != nil {
				return err
			}
		}
		if awaitedID != "" {
			if err := r.appendEvidence(store, invocation.RunID, "checks_resumed", map[string]any{"target": map[string]any{"kind": target, "url": task.URL}}); err != nil {
				return err
			}
		}
		if task.TriggerReason == "pull_request_feedback" {
			count, err := m.code.YieldPullRequestChecks(ctx, pullURL)
			payload := map[string]any{"target": map[string]any{"kind": target, "url": task.URL}}
			switch {
			case err == nil && count != 0:
				payload["count"] = count
				_ = r.appendEvidence(store, invocation.RunID, "checks_yielded", payload)
			case err != nil && !errors.Is(err, base.ErrServiceUnsupported):
				payload["error"] = err.Error()
				_ = r.appendEvidence(store, invocation.RunID, "checks_yield_failed", payload)
			}
		}
		if b := r.opts.Runner.Boundary; b != nil {
			initial = b.Instructions.Take(key)
			inputs := slices.DeleteFunc(slices.Clone(initial), func(i execution.Instruction) bool { return i.Service == "desktop" })
			if d := selection.direct; d != nil {
				inputs = append(inputs, d.input)
				slices.SortStableFunc(inputs, func(a, b execution.Instruction) int { return strings.Compare(a.Position, b.Position) })
			}
			if len(inputs) > 0 {
				raw, err := json.Marshal(inputs)
				if err != nil {
					return err
				}
				payload["chat_instructions"] = raw
			}
			// The admitted run now has its input. Record the reply obligation before
			// the guest can comment, even for providers without a live instruction window.
			if d := selection.direct; d != nil {
				if err := r.appendEvidence(store, invocation.RunID, "instruction_delivered", execution.InstructionEvidence([]execution.Instruction{d.input})); err != nil {
					return err
				}
				d.started <- invocation.RunID
			}
		}
		return nil
	}
	after := func(ctx context.Context, execution *commands.Started, refusal *commands.Refusal) *commands.Refusal {
		id := execution.ID()
		settle(refusal == nil)
		m.runnerNotices(ctx, r, store, task, id, refusal)
		if ctx.Err() != nil || refusal != nil && (refusal.Code == "execution_deferred" || refusal.Code == "execution_interrupted") {
			return refusal
		}
		record, err := store.Read(id)
		if err != nil {
			r.opts.Setting.Log.Warn("cannot read workflow completion", "error", err)
		}
		if refusal == nil && record != nil && record.Result != nil {
			r.replyInstructions(ctx, record)
			if source != "manual" {
				m.notifyCompletion(ctx, r, task, execution, record)
			}
			return nil
		}
		if execution.Interrupted() {
			return &commands.Refusal{Status: 503, Code: "execution_interrupted"}
		}
		if refusal == nil {
			refusal = &commands.Refusal{Status: 400, Code: "run_completion_missing"}
		}
		m.holdFailure(ctx, r, store, selection, execution, target, source, refusal)
		if refusal.FailureCategory == "rate_limited" {
			execution.RecordWorkflowEvent("workflow.rate_limited", map[string]any{"category": "rate_limited", "retry_after_at": refusal.RetryAt,
				"retry_after_text": refusal.RetryText, "subject_id": task.URL, "source_event_id": ""})
			return nil
		}
		return refusal
	}
	work := commands.Work{
		Additional: selected.additional,
		Source:     source, Kind: kind, Subject: subject, Identity: slot, Invocation: invocation, Repair: task.Repair, Before: before, After: after, InputAccepted: func() { settle(true) },
		Attributes: map[string]string{"target.kind": target, "target.url": task.URL, "target.label": task.Label, "target.title": task.Title,
			"target.provider": task.Provider, "service_run_id": r.id},
	}
	if source != "manual" {
		work.Interrupted = r.interrupted
	}
	work.Place = r.place
	return r.opts.Runner.StartWork(r.opts.Setting, request, m.language, work)
}

func (r *running) appendEvidence(store observability.RunStore, id, kind string, payload any) error {
	s := r.opts.Setting
	return s.AppendEvidence(store, id, kind, payload)
}

// runnerNotices tells the work item what became of the machine its run
// worked on: the checkout it left on a runner gone quiet moved, or the run's
// runner went away under it.
func (m *member) runnerNotices(ctx context.Context, r *running, store observability.RunStore, task *branvil.Task, id string, refusal *commands.Refusal) {
	var keys []string
	if record, err := store.Read(id); err == nil && record != nil && record.Attributes["runner_lost_checkout"] == "true" {
		keys = append(keys, "cli.server.member_runner_checkout_moved")
	}
	if refusal != nil && refusal.FailureCategory == commands.RunnerInterrupted {
		keys = append(keys, "cli.server.member_runner_interrupted")
	}
	for _, key := range keys {
		status, err := base.NewWorkflowStatus(base.WorkflowStatusFields{Reason: base.ReasonNotice, PersonID: m.person, RunID: id, Subject: task.URL})
		if err != nil {
			continue
		}
		body := base.T(m.language, key)
		if task.PullRequestURL != nil {
			_, err = m.code.CommentPull(ctx, task.URL, body, &status)
		} else {
			_, err = m.tickets.CommentTicket(ctx, task.URL, body, &status)
		}
		if err != nil {
			r.opts.Setting.Log.Warn("cannot tell the work item of its runner", "error", err)
		}
	}
}

func (m *member) holdFailure(ctx context.Context, r *running, store observability.RunStore, selection *selectedTask, execution *commands.Started, target, source string, refusal *commands.Refusal) {
	task := selection.Task
	id := execution.ID()
	key := "drivers.task_scheduler.task_error"
	if refusal.FailureCategory == "timeout" {
		key = "drivers.task_scheduler.turn_timeout"
	}
	fields := base.WorkflowStatusFields{Reason: base.ReasonFailed, PersonID: m.person, RunID: id, Subject: task.URL}
	if refusal.FailureCategory == "rate_limited" {
		fields.Reason = base.ReasonRateLimited
		fields.RetryAfterAt, fields.RetryAfterText = refusal.RetryAt, refusal.RetryText
	}
	status, _ := base.NewWorkflowStatus(fields)
	body := base.T(m.language, key, "hours", "3")
	if fields.Reason == base.ReasonRateLimited {
		body = rateLimitNotice(m.language, fields.RetryAfterAt, fields.RetryAfterText)
	} else if refusal.FailureCategory == commands.RunnerCapacity {
		body = refusal.Reason
	} else if spoken := execution.Speak(ctx, body); spoken != "" {
		body = spoken
	}
	if ctx.Err() != nil || execution.Interrupted() {
		return
	}
	var result branvil.Written[*branvil.CommentView]
	var err error
	if task.PullRequestURL != nil {
		result, err = m.code.CommentPull(ctx, task.URL, body, &status)
	} else {
		result, err = m.tickets.CommentTicket(ctx, task.URL, body, &status)
	}
	payload := map[string]any{"target": map[string]any{"kind": target, "url": task.URL}, "status": status.Payload()}
	if err == nil && result.View != nil {
		payload["url"] = result.View.URL
		selection.failureComment = result.View.URL
	}
	if err := r.appendEvidence(store, id, "work_held", payload); err != nil {
		r.opts.Setting.Log.Warn("cannot record the failed run's hold", "error", err)
	}
	if err == nil && result.View != nil && fields.Reason == base.ReasonFailed && !task.Repair && source == "routine" {
		m.notify(ctx, r, task, execution, workNotice{source: source, id: id, reason: "failed", comment: result.View.URL, body: result.View.Body})
	}
}

func (m *member) stopDependencies(ctx context.Context, record *observability.RunRecord) ([]*branvil.TicketView, error) {
	var roots []*branvil.TicketView
	if record.WorkKind == "ticket" {
		ticket, err := m.tickets.TicketView(ctx, record.Result.SubjectID)
		if err != nil {
			return nil, err
		}
		roots = []*branvil.TicketView{ticket}
	} else if pull := record.WorkIdentity["pull_request_url"]; pull != "" && record.WorkKind != "pull_request_review" {
		tickets, err := execution.PullAuthorTickets(ctx, m.code, m.tickets, pull, m.person)
		if err != nil {
			return nil, err
		}
		roots = tickets
	}
	return m.relatedOpen(ctx, roots, func(t *branvil.TicketView) []branvil.TicketRef { return t.BlockedBy })
}

func (r *running) patrolsTicket(ticket *branvil.TicketView) bool {
	return r.settings.Routine && !ticket.Interactive && ticket.InteractiveAncestor == nil &&
		(ticket.Lane == "ready" || ticket.Lane == "in_progress") && ticket.Assignee != nil &&
		slices.ContainsFunc(r.members, func(worker *member) bool {
			return strings.EqualFold(worker.person, ticket.Assignee.Name) && worker.tickets != nil && slices.Contains(worker.routines, TicketCommand)
		})
}

func (m *member) notifyCompletion(ctx context.Context, r *running, task *branvil.Task, execution *commands.Started, record *observability.RunRecord) {
	completion := record.Result.Status
	if completion != observability.Asking && completion != observability.Blocked {
		return
	}
	suppress := len(record.Result.WaitingFor) != 0
	for _, person := range record.Result.WaitingFor {
		if !slices.ContainsFunc(r.members, func(worker *member) bool { return worker.person == person }) {
			suppress = false
			break
		}
	}
	var outside []*branvil.TicketView
	if len(record.Result.WaitingFor) == 0 {
		deps, err := m.stopDependencies(ctx, record)
		if err != nil {
			r.opts.Setting.Log.Warn("cannot read work stop dependencies", "error", err)
		} else if len(deps) > 0 {
			outside = slices.DeleteFunc(deps, r.patrolsTicket)
			suppress = len(outside) == 0
		}
	}
	if suppress {
		trace, err := observability.ResumeTrace(r.opts.Setting.Recorder.Diagnostics(r.opts.Setting.Workspace), record.Source, record.RunID)
		if err == nil {
			url := task.URL
			if task.PullRequestURL != nil {
				url = *task.PullRequestURL
			}
			trace.Event("work_stop.suppressed", map[string]any{"run_id": record.RunID, "reason": completion, "url": url, "waiting_for": record.Result.WaitingFor})
		}
		return
	}
	var comment, latest string
	for _, raw := range record.ProviderEvidence {
		item, _ := raw.(map[string]any)
		switch item["type"] {
		case "issue_comment", "pr_comment", "pr_review", "pr_review_comment", "pr_reply":
			payload, _ := item["payload"].(map[string]any)
			url, _ := payload["url"].(string)
			if url == "" {
				continue
			}
			target, _ := payload["target"].(map[string]any)
			latest = url
			if target["url"] == task.URL {
				comment = url
			}
		}
	}
	if comment == "" {
		comment = latest
	}
	var body string
	if comment != "" {
		source := m.code
		if task.PullRequestURL == nil {
			source = m.tickets
		}
		var err error
		body, err = source.OwnCommentBody(ctx, comment)
		if err != nil {
			r.opts.Setting.Log.Warn("cannot read work stop comment", "person", m.person)
		}
	}
	m.notify(ctx, r, task, execution, workNotice{source: record.Source, id: record.RunID, reason: string(completion), comment: comment, body: body, outside: outside})
}

type workNotice struct {
	source, id, reason string
	comment, body      string
	summary            string
	outside            []*branvil.TicketView
}

func (m *member) notify(ctx context.Context, r *running, task *branvil.Task, execution *commands.Started, n workNotice) {
	if r.opts.Host == nil {
		return
	}
	url := task.URL
	if task.PullRequestURL != nil {
		url = *task.PullRequestURL
	}
	language := r.ownerLanguage()
	title := base.T(language, "capabilities.work_stops."+n.reason, "name", m.name, "item", strings.TrimSpace(task.Label+" "+task.Title))
	var body []string
	if n.summary != "" {
		body = append(body, n.summary)
	}
	mask, complete := r.opts.Runner.NotificationMask(r.opts.Setting, execution)
	if len(n.outside) != 0 {
		body = append(body, base.T(language, "capabilities.work_stops.dependencies"))
		for _, dep := range n.outside {
			body = append(body, "#"+dep.Key+" "+dep.Title+" "+dep.URL)
		}
	}
	if n.comment != "" {
		body = append(body, base.T(language, "capabilities.work_stops.comment", "url", n.comment))
	}
	if n.body != "" {
		if !complete {
			r.opts.Setting.Log.Warn("cannot mask work stop comment", "person", m.person)
		} else {
			// Leave room for the heading and links.
			const limit = 3500
			preview := []rune(mask.Local(n.body).(string))
			key := "capabilities.work_stops.body"
			if len(preview) > limit {
				preview = preview[:limit]
				key = "capabilities.work_stops.excerpt"
			}
			body = append(body, base.T(language, key, "body", string(preview)))
		}
	}
	kind := branvil.NoticeStopped
	if n.reason == string(observability.Asking) {
		kind = branvil.NoticeQuestion
	}
	delivered := m.tellOwner(ctx, r, mask, branvil.OwnerNotice{Kind: kind, Title: title, URL: url, Body: strings.Join(body, "\n")})
	trace, err := observability.ResumeTrace(r.opts.Setting.Recorder.Diagnostics(r.opts.Setting.Workspace), n.source, n.id)
	if err == nil {
		trace.Event("work_stop.notified", map[string]any{"run_id": n.id, "reason": n.reason, "url": url, "comment_url": n.comment, "delivered": delivered})
	}
}

func rateLimitNotice(language, at, hint string) string {
	const prefix = "commands.workflows.common."
	key, guidance, retry := "rate_limited_escalation", "rate_limited_retry_ticket", hint
	if reset, err := time.Parse(time.RFC3339, strings.TrimSpace(at)); err == nil {
		key, guidance, retry = key+"_with_reset", "rate_limited_retry_at", reset.Local().Format("2006-01-02 15:04:05-07:00")
	} else if hint != "" {
		key += "_with_hint"
	}
	return base.T(language, prefix+key, "retry_after", retry, "retry_guidance", base.T(language, prefix+guidance))
}

// ManualTicket selects a workflow on demand and executes it through the
// same admission used by the periodic patrol.
func ManualTicket(ctx context.Context, opts Options, request protocol.RunRequest, language string, place *commands.Place) (commands.Ran, *commands.Refusal) {
	setting := opts.Setting
	if refusal := commands.ValidateRequest(setting, request); refusal != nil {
		return commands.Ran{}, refusal
	}
	if setting.Workspace == "" {
		return commands.Ran{}, &commands.Refusal{Status: 400, Code: "config_not_found"}
	}
	root := filepath.Join(setting.Workspace, ".guildbotics", "config")
	team, refusal := commands.LoadTeam(setting.Log, root, setting.IdentityRoot)
	if refusal != nil {
		return commands.Ran{}, refusal
	}
	person, refusal := commands.SelectPerson(team, request.Person)
	if refusal != nil {
		return commands.Ran{}, refusal
	}
	if person.PersonType != "agent" {
		return commands.Ran{}, &commands.Refusal{Status: 400, Code: "human_subject", Reason: base.T(language, "cli.member.human_subject")}
	}
	members, err := makeMembers(opts, wallTime(setting.Now().Local()), person.PersonID)
	if err != nil {
		refusal, _ := opts.Runner.SelectionFailure(setting, language, err)
		return commands.Ran{}, refusal
	}
	for _, m := range members {
		if m.person != person.PersonID {
			continue
		}
		m.language = language
		if err := opts.Runner.ToolsAllowed(setting, nil, m.person, TicketCommand); err != nil {
			return commands.Ran{}, commands.ToolRefusal(err, language)
		}
		run := &running{opts: opts, members: members, place: place}
		task, _, err := m.nextTask(ctx, run, "manual")
		if err != nil {
			refusal, _ := opts.Runner.SelectionFailure(setting, language, err)
			return commands.Ran{}, refusal
		}
		if task == nil {
			return commands.Ran{}, nil
		}
		// The ticket's run works as the patrol's does: where and on what the
		// request would have a command work is not the ticket's.
		return m.runTicket(ctx, run, task, "manual", wallTime(setting.Now().Local()), protocol.RunRequest{
			Command: TicketCommand, Person: &m.person, ExpectedWorkspace: request.ExpectedWorkspace,
			ExpectedCommandFileID: request.ExpectedCommandFileID, ExpectedCommandFileRevision: request.ExpectedCommandFileRevision,
		})
	}
	return commands.Ran{}, &commands.Refusal{Status: 400, Code: "person_not_found"}
}
