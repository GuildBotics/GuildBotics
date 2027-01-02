package scheduler

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/ops/chat"
	"guildbotics/go/internal/server/ops/commands"
	"guildbotics/go/internal/server/ops/execution"
	"guildbotics/go/internal/server/runhistory"
	"guildbotics/go/internal/wire"
)

// TicketCommand is the only manual command whose target is selected by patrol.
const TicketCommand = "workflows/ticket_driven_workflow"

type outcome uint8

const (
	deferred outcome = iota
	succeeded
	failed
	failedRepair
	launched
)

type heartbeat struct {
	Person string `json:"person_id"`
	Last   string `json:"last_routine_at"`
	Next   string `json:"next_routine_at"`
}

type pendingSchedule struct {
	line        string
	rules       []*scheduled
	at, readyAt time.Time
}

type member struct {
	participation      atomic.Pointer[config.Mapping]
	requests           chan func(context.Context, bool)
	nextInstruction    time.Time
	lastSource         string
	environmentProblem string
	// device is the Hub as the cycle under way found it.
	device                                                *environment.Device
	toolProblems                                          map[string]string
	person, name, language                                string
	tickets, code                                         branvil.PatrolSource
	scheduled                                             []*scheduled
	scheduleRows                                          []any
	scheduleProblem                                       string
	savedSchedules                                        []byte
	failedCommands                                        map[string]bool
	routines                                              []string
	pending                                               []*pendingSchedule
	routineIndex                                          int
	nextCheck, nextRoutine, nextRoutineCheck, patrolRetry time.Time
	patrol, woken                                         bool
	attempted                                             map[string]bool
	dispatch                                              func(string, func(context.Context) outcome, func(outcome)) outcome
	heartbeat                                             atomic.Pointer[heartbeat]
}

func makeMembers(opts Options, now time.Time, only string) ([]*member, error) {
	root := filepath.Join(opts.Setting.Workspace, ".guildbotics", "config")
	team, err := config.LoadTeam(root, opts.Setting.IdentityRoot)
	if err != nil {
		return nil, err
	}
	project, err := config.ReadProject(root)
	if err != nil {
		return nil, err
	}
	object := func(v any) map[string]any { val, _ := v.(map[string]any); return val }
	services := object(project["services"])
	branvilConfigured := func(kind string) bool {
		name, _ := object(services[kind])["name"].(string)
		return strings.EqualFold(name, "branvil")
	}
	var hostWorkspace string
	if opts.Host != nil && (branvilConfigured("ticket_service") || branvilConfigured("code_hosting_service")) {
		hostWorkspace, err = opts.Host.AgentWorkspace(opts.Setting.Workspace)
		if err != nil {
			return nil, err
		}
	}
	roster := team.AgentNames()
	var members []*member
	for _, p := range team.Members {
		if p.PersonType != "agent" || only != "" && p.PersonID != only || only == "" && !p.IsActive {
			continue
		}
		m := &member{requests: make(chan func(context.Context, bool)), person: p.PersonID, name: p.Name, language: team.Language, attempted: make(map[string]bool), toolProblems: make(map[string]string)}
		if hostWorkspace != "" {
			agent := opts.Host.Agent(hostWorkspace, p.PersonID, p.Name, roster)
			if branvilConfigured("ticket_service") {
				m.tickets = agent
			}
			if branvilConfigured("code_hosting_service") {
				m.code = agent
			}
		}
		if only == "" {
			if err := m.readSchedules(root, now, true); err != nil {
				return nil, err
			}
		}
		members = append(members, m)
	}
	return members, nil
}

func (m *member) readSchedules(root string, now time.Time, startup bool) error {
	file, err := config.ReadParticipation(root, m.person)
	if err != nil {
		return err
	}
	metadata := file.Plain()
	if err = m.applySchedules(metadata, now, startup); err != nil {
		return config.WrapFile(filepath.Join(root, "team", "members", m.person, "member.yml"), err)
	}
	m.participation.Store(&file)
	return nil
}

func (m *member) applySchedules(metadata map[string]any, now time.Time, startup bool) error {
	if raw, exists := metadata["routine_commands"]; startup && exists {
		rows, ok := raw.([]any)
		if !ok {
			return errors.New("routine_commands must be a list")
		}
		for _, row := range rows {
			line, ok := row.(string)
			if !ok {
				return errors.New("routine command must be a string")
			}
			m.routines = append(m.routines, line)
		}
	}
	raw, exists := metadata["task_schedules"]
	if !exists {
		raw = []any{}
	}
	rows, ok := raw.([]any)
	if !ok {
		return errors.New("task_schedules must be a list")
	}
	if reflect.DeepEqual(m.scheduleRows, rows) {
		return nil
	}
	// Match identical entries one-to-one, including repeated rules.
	type key struct{ line, spec string }
	previous := make(map[key][]*scheduled)
	for _, s := range m.scheduled {
		k := key{s.line, s.spec}
		previous[k] = append(previous[k], s)
	}
	var next []*scheduled

	for _, raw := range rows {
		row, _ := raw.(map[string]any)
		line, ok := row["command"].(string)
		if !ok {
			return errors.New("schedule command must be a string")
		}
		rules, ok := row["schedules"].([]any)
		if !ok {
			return errors.New("schedules must be a list")
		}
		for _, rule := range rules {
			spec, ok := rule.(string)
			if !ok {
				return errors.New("schedule must be a string")
			}
			k := key{line, spec}
			if matches := previous[k]; len(matches) > 0 {
				next = append(next, matches[0])
				previous[k] = matches[1:]
				continue
			}
			s, err := parseSchedule(line, spec, now)
			if err != nil {
				return err
			}
			// A random draw can precede its future boundary.
			if !startup && !s.due.After(now) {
				s.executed = true
			}
			next = append(next, &s)
		}
	}
	m.scheduled, m.scheduleRows = next, rows
	m.pending = slices.DeleteFunc(m.pending, func(p *pendingSchedule) bool { return !p.retained(next) })
	return nil
}

func (m *member) cycle(ctx context.Context, r *running, wake bool, local time.Time) outcome {
	m.woken = m.woken || wake
	if r.opts.Host != nil && !r.opts.Host.MemberRunsEnabled() {
		return deferred
	}
	device, err := r.opts.Runner.Available(ctx, r.opts.Setting)
	if err != nil {
		reason := err.Error()
		if reason != m.environmentProblem {
			r.opts.Setting.Log.Warn(base.T(m.language, "drivers.task_scheduler.environment_deferred", "reason", reason), "person", m.person)
			m.environmentProblem = reason
		}
		return deferred
	}
	if m.environmentProblem != "" {
		r.opts.Setting.Log.Info(base.T(m.language, "drivers.task_scheduler.environment_resumed"), "person", m.person)
		m.environmentProblem = ""
	}
	m.device = device
	now := wallTime(local)
	started := r.opts.Setting.Now()
	settings := r.settings
	if result, handled := m.instructions(ctx, r, now); handled {
		m.lastSource = "routine"
		return result
	}
	if settings.Scheduled && !now.Before(m.nextCheck) {
		m.nextCheck = now.Add(time.Minute)
		root := filepath.Join(r.opts.Setting.Workspace, ".guildbotics", "config")
		if err := m.readSchedules(root, now, false); err != nil {
			if reason := err.Error(); reason != m.scheduleProblem {
				r.opts.Setting.Log.Warn(base.T(m.language, "drivers.task_scheduler.schedule_reload_failed", "reason", reason))
				m.scheduleProblem = reason
			}
		} else {
			m.scheduleProblem = ""
		}
		for _, schedule := range m.scheduled {
			if !m.allowed(r, schedule.line, "scheduled") {
				continue
			}
			ready, err := schedule.ready(now)
			if err != nil {
				m.lastSource = "scheduled"
				return failed
			}
			if ready {
				m.enqueue(schedule, now)
			}
		}
		m.checkpoint(r)
	}
	if settings.Scheduled {
		i := slices.IndexFunc(m.pending, func(p *pendingSchedule) bool {
			return !now.Before(p.readyAt) && m.allowed(r, p.line, "scheduled")
		})
		if i >= 0 {
			pending := m.pending[i]
			m.pending = slices.Delete(m.pending, i, i+1)
			m.lastSource = "scheduled"
			return m.runLine(ctx, r, pending.line, "scheduled", pending.at, func(result outcome) {
				m.finishSchedule(r, pending, result)
			})
		}
	}
	routineDue := !now.Before(m.nextRoutineCheck) && (m.patrol || !now.Before(m.nextRoutine))
	woken := !routineDue && m.woken && slices.Contains(m.routines, TicketCommand)
	if settings.Routine && (routineDue || woken) && len(m.routines) > 0 {
		line := m.routines[m.routineIndex%len(m.routines)]
		if woken || m.patrol {
			line = TicketCommand
		}
		patrol := line == TicketCommand
		run := line != "" && (!patrol || !now.Before(m.patrolRetry))
		if run && !m.allowed(r, line, "routine") {
			run = false
			m.nextRoutineCheck = now.Add(time.Minute)
			if patrol {
				m.patrolRetry = m.nextRoutineCheck
			}
			if !woken && !m.patrol {
				m.routineIndex++
			}
		}
		if run {
			if !woken && !m.patrol {
				m.routineIndex++
			}
			if !woken {
				m.nextRoutineCheck = now.Add(time.Minute)
			}
			m.lastSource = "routine"
			result, exhausted := deferred, true
			if patrol {
				m.woken = false
				result, exhausted = m.patrolCycle(ctx, r, "routine", now, nil)
				m.patrolRetry = time.Time{}
				if result != succeeded && result != launched {
					m.patrolRetry = now.Add(time.Minute)
				}
				if result == launched && !exhausted {
					m.nextRoutineCheck = now
				}
			} else {
				result = m.runLine(ctx, r, line, "routine", now, nil)
			}
			if woken {
				m.woken = !exhausted
			} else {
				m.patrol = !exhausted
			}
			if exhausted && !woken {
				done := now.Add(r.opts.Setting.Now().Sub(started))
				m.nextRoutine = done.Add(time.Duration(settings.RoutineInterval) * time.Minute)
				stamp := func(at time.Time) string { return base.FormatRFC3339(localTime(at, local.Location())) }
				m.heartbeat.Store(&heartbeat{Person: m.person, Last: stamp(done), Next: stamp(m.nextRoutine)})
			}
			return result
		}
	}
	if settings.EventQueue && r.opts.Chat != nil && m.allowed(r, chat.Command, "event_queue") {
		m.lastSource = "event_queue"
		work, err := r.opts.Chat.Next(ctx, m.person)
		if err != nil {
			r.opts.Setting.Log.Warn("chat work could not be received", "person", m.person, "error", err)
		}
		if work != nil && err == nil {
			work.Work.Source = "event_queue"
			attributes := map[string]string{"service_run_id": r.id}
			maps.Copy(attributes, work.Work.Attributes)
			work.Work.Attributes = attributes
			if r.opts.Runner != nil && r.opts.Runner.Guest != nil {
				store := observability.OpenRunStore(r.opts.Setting.Workspace)
				work.Work.Before = func(context.Context) error {
					return r.appendEvidence(store, work.Work.RunID, "chat_batch", map[string]any{"event_ids": work.EventIDs})
				}
				return m.submit(ctx, "event_queue", func(ctx context.Context) outcome {
					settled := false
					settle := func(ctx context.Context, refusal *commands.Refusal) {
						settled = true
						if ctx.Err() == nil && work.Settle != nil {
							if err := work.Settle(ctx, refusal); err != nil {
								r.opts.Setting.Log.Warn("cannot settle chat work", "person", m.person, "error", err)
							}
						}
					}
					work.Work.After = func(ctx context.Context, _ *commands.Started, refusal *commands.Refusal) *commands.Refusal {
						settle(ctx, refusal)
						return refusal
					}
					start, refusal := r.opts.Runner.StartWork(r.opts.Setting, work.Request, m.language, work.Work)
					if refusal == nil {
						_, refusal = start.Run(ctx)
					}
					// A competing run claimed the thread after selection. Leave the
					// batch pending for ThreadBusy to gate on the next poll.
					if !settled && (refusal == nil || !refusal.WorkBusy) {
						settle(ctx, refusal)
					}
					return m.disposition(ctx, r, work.Request.Command, refusal)
				}, nil)
			}
		}
	}
	return deferred
}

// allowed is whether the AI CLI tools the command line needs may be used for
// source. One that may not waits unstarted, its reason told once; a chat
// request whose tool is not chosen goes on, to be told so in its thread.
func (m *member) allowed(r *running, line, source string) bool {
	words, err := splitCommand(line)
	if err != nil || len(words) == 0 || r.opts.Runner == nil {
		return true
	}
	if err := r.opts.Runner.ToolsAllowed(r.opts.Setting, m.device, m.person, words[0], words[1:]...); err != nil {
		if _, unchosen := errors.AsType[*environment.NotAllowed](err); unchosen && source == "event_queue" {
			return true
		}
		if reason := environment.Spoken(err, m.language); reason != m.toolProblems[line] {
			r.opts.Setting.Log.Warn(base.T(m.language, "drivers.task_scheduler.environment_deferred", "reason", reason), "person", m.person, "command", words[0])
			m.toolProblems[line] = reason
		}
		return false
	}
	delete(m.toolProblems, line)
	return true
}

func (m *member) submit(ctx context.Context, source string, run func(context.Context) outcome, finish func(outcome)) outcome {
	if m.dispatch != nil {
		return m.dispatch(source, run, finish)
	}
	result := run(ctx)
	if finish != nil {
		finish(result)
	}
	return result
}

func (m *member) runLine(ctx context.Context, r *running, line, source string, at time.Time, finish func(outcome)) outcome {
	words, err := splitCommand(line)
	work := commands.Work{Source: source, Kind: line, Identity: m.slot(source, line, at),
		Attributes: map[string]string{"service_run_id": r.id}}
	if err != nil || len(words) == 0 {
		work.InvalidLine = true
		words = []string{"command"}
		if raw := strings.Fields(line); len(raw) > 0 {
			words[0] = raw[0]
		}
	} else if words[0] == TicketCommand {
		result, _ := m.patrolWithFinish(ctx, r, source, at, words[1:], finish)
		return result
	} else {
		trigger := wire.WorkflowInvocationTriggerTypeGeneric
		if source == "scheduled" {
			trigger = wire.WorkflowInvocationTriggerTypeScheduled
			work.Interrupted = r.interrupted
		}
		work.Invocation = &wire.CommandRequestJsonInvocation{Command: words[0], PersonID: m.person,
			Source: wire.WorkflowInvocationSource(source), TriggerType: trigger}
	}
	return m.submitCommand(ctx, r, source, words[0], nil, func(context.Context) (*commands.Started, *commands.Refusal) {
		return r.opts.Runner.StartWork(r.opts.Setting, protocol.RunRequest{Command: words[0], Person: &m.person, Args: words[1:]}, m.language, work)
	}, finish)
}

// Send notices and update the command's failure streak on the worker, in
// completion order, even when multiple occurrences are running together.
func (m *member) submitCommand(ctx context.Context, r *running, source, name string, task *selectedTask, start func(context.Context) (*commands.Started, *commands.Refusal), finish func(outcome)) outcome {
	var started *commands.Started
	var refusal *commands.Refusal
	return m.submit(ctx, source, func(ctx context.Context) outcome {
		if r.opts.Runner == nil || r.opts.Runner.Guest == nil {
			return deferred
		}
		started, refusal = start(ctx)
		if refusal == nil {
			_, refusal = started.Run(ctx)
		}
		result := m.disposition(ctx, r, name, refusal)
		if task != nil && task.Repair && result == failed {
			return failedRepair
		}
		return result
	}, func(result outcome) {
		if source == "scheduled" {
			var id string
			if started != nil {
				id = started.ID()
			}
			if task != nil && result == failed && refusal != nil && r.opts.Host != nil {
				title, link := m.scheduledFailure(r, name, id, refusal)
				m.notify(ctx, r, task.Task, started, workNotice{source: source, id: id, reason: "failed",
					comment: task.failureComment, summary: title + "\n" + link})
			} else {
				m.scheduledResult(ctx, r, name, started, id, refusal, result)
			}
		}
		if finish != nil {
			finish(result)
		}
	})
}

func (r *running) lastParticipation(person string) *config.Mapping {
	for _, worker := range r.members {
		if worker.person == person {
			return worker.participation.Load()
		}
	}
	return nil
}

func (m *member) disposition(ctx context.Context, r *running, name string, refusal *commands.Refusal) outcome {
	if refusal == nil || refusal.Code == "execution_duplicate" {
		return succeeded
	}
	if refusal.Code == "execution_deferred" || refusal.Code == "execution_interrupted" || refusal.FailureCategory == commands.ToolNotAllowed || ctx.Err() != nil {
		return deferred
	}
	r.opts.Setting.Log.Warn("member command failed", "person", m.person, "command", name, "code", refusal.Code)
	return failed
}

func (m *member) slot(source, line string, at time.Time) observability.WorkIdentity {
	return observability.WorkIdentity{"slot_kind": source, "person_id": m.person, "command": line, "slot": at.Truncate(time.Minute).Format("2006-01-02T15:04:05")}
}

func AttemptLimit(raw string) int {
	number, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return 5
	}
	return max(1, number)
}

func (m *member) patrolCycle(ctx context.Context, r *running, source string, at time.Time, args []string) (outcome, bool) {
	return m.patrolWithFinish(ctx, r, source, at, args, nil)
}

func (m *member) patrolWithFinish(ctx context.Context, r *running, source string, at time.Time, args []string, finish func(outcome)) (outcome, bool) {
	if m.tickets == nil {
		if finish != nil {
			finish(deferred)
		}
		return deferred, true
	}
	task, exhausted, err := m.nextTask(ctx, r, source)
	result := succeeded
	if err != nil {
		result = m.selectionFailed(ctx, r, source, err)
		if finish != nil {
			finish(result)
		}
	} else if task != nil {
		result = m.submitCommand(ctx, r, source, TicketCommand, task, func(ctx context.Context) (*commands.Started, *commands.Refusal) {
			return m.prepareTicket(ctx, r, task, source, at, protocol.RunRequest{Command: TicketCommand, Person: &m.person, Args: args})
		}, func(result outcome) {
			if result == deferred {
				delete(m.attempted, task.URL)
				if source == "routine" && m.dispatch != nil {
					// A launched run can defer after its scan ended.
					m.woken = true
					m.patrolRetry = wallTime(r.opts.Setting.Now().Local()).Add(time.Minute)
				}
			}
			if finish != nil {
				finish(result)
			}
		})
		if result == deferred {
			exhausted = false
		} else {
			m.attempted[task.URL] = true
		}
	} else {
		if source == "scheduled" {
			m.scheduledResult(ctx, r, TicketCommand, nil, "", nil, succeeded)
		}
		if finish != nil {
			finish(result)
		}
	}
	if exhausted {
		clear(m.attempted)
	}
	return result, exhausted
}

type selectedTask struct {
	*branvil.Task
	work           ticketWork
	direct         *directInput
	failureComment string
	// limited is whether starting it takes a place under the ticket limit.
	limited bool
}

// Follow open dependencies in either direction. Several paths can
// converge on the same ticket, which should be read and reported once.
func (m *member) relatedOpen(ctx context.Context, roots []*branvil.TicketView, links func(*branvil.TicketView) []branvil.TicketRef) ([]*branvil.TicketView, error) {
	seen := map[string]bool{}
	var related []*branvil.TicketView
	for len(roots) > 0 {
		current := roots[0]
		roots = roots[1:]
		if current.State != "open" {
			continue
		}
		for _, link := range links(current) {
			if link.State != "open" || seen[link.URL] {
				continue
			}
			seen[link.URL] = true
			t, err := m.tickets.TicketView(ctx, link.URL)
			if err != nil {
				return nil, err
			}
			if t.State == "open" {
				related = append(related, t)
				roots = append(roots, t)
			}
		}
	}
	return related, nil
}

func (m *member) ticketWait(ctx context.Context, r *running, url string) (string, error) {
	s := r.opts.Setting
	limits, err := execution.ActiveLimits(s.Workspace, s.Now())
	if err != nil {
		return "", err
	}
	roots := config.CommandRoots{Config: filepath.Join(s.Workspace, ".guildbotics", "config"), Templates: filepath.Join(r.opts.Runner.PackageDir(), "templates")}
	if _, limited, err := limits.Ticket(roots, m.person, m.language); err != nil || limited {
		return "rate_limited", err
	}
	count, err := m.tickets.InProgressTicketCount(ctx)
	if err != nil || count < int(r.settings.TicketLimit) {
		return "", err
	}
	ticket, err := m.tickets.TicketView(ctx, url)
	if err != nil {
		return "", err
	}
	waiting, err := m.relatedOpen(ctx, []*branvil.TicketView{ticket}, func(t *branvil.TicketView) []branvil.TicketRef { return t.Blocks })
	if slices.ContainsFunc(waiting, func(t *branvil.TicketView) bool { return t.Lane == "in_progress" }) {
		return "", err
	}
	return "limit", err
}

// startTicket counts again as it moves a limited ticket: members select at
// the same time and share one limit.
func (m *member) startTicket(ctx context.Context, r *running, task *selectedTask) error {
	r.starting.Lock()
	defer r.starting.Unlock()
	if task.limited {
		reason, err := m.ticketWait(ctx, r, task.URL)
		if err != nil {
			return err
		}
		if reason != "" {
			return base.ServiceDiagnostic(base.ServiceUnavailable, "cli.server.ticket_"+reason, nil)
		}
	}
	_, err := m.tickets.MoveTicket(ctx, task.URL, "in_progress")
	return err
}

func (m *member) nextTask(ctx context.Context, r *running, source string) (*selectedTask, bool, error) {
	if m.tickets == nil {
		return nil, true, base.ErrServiceUnsupported
	}
	store := observability.OpenRunStore(r.opts.Setting.Workspace)
	records, err := store.MemberRecords(m.person)
	if err != nil {
		return nil, true, err
	}
	history := runhistory.Read(m.person, records)
	var all []branvil.Task
	if m.code != nil {
		all, err = m.code.PullRequestCandidates(ctx, history)
		if err != nil {
			return nil, true, err
		}
	}
	tickets, err := m.tickets.TicketCandidates(ctx, history)
	if err != nil {
		return nil, true, err
	}
	all = append(all, tickets...)
	slices.SortStableFunc(all, func(a, b branvil.Task) int {
		if a.Repair == b.Repair {
			return 0
		}
		if a.Repair {
			return -1
		}
		return 1
	})
	mentions := runhistory.Mentions(m.person, records)
	var rateLimited bool
	all = slices.DeleteFunc(all, func(t branvil.Task) bool { return m.attempted[t.URL] || mentions.Processed(&t) })
	// Another candidate may still run. If none does, keep the slot on an outage.
	var outage error
candidates:
	for i, candidate := range all {
		fresh, err := store.MemberRecords(m.person)
		var task *branvil.Task
		if err == nil {
			history := runhistory.Read(m.person, fresh)
			if candidate.PullRequestURL == nil {
				task, err = m.tickets.RefreshTicket(ctx, candidate.URL, history)
			} else {
				task, err = m.code.RefreshPullRequest(ctx, candidate.URL, history)
			}
		}
		if err != nil {
			if selectionDeferred(ctx, err) {
				return nil, false, err
			}
			m.attempted[candidate.URL] = true
			return nil, i == len(all)-1, err
		}
		if task == nil || runhistory.Mentions(m.person, fresh).Processed(task) {
			continue
		}
		work, err := m.ticketWork(ctx, r.opts.Setting.Workspace, task)
		if err != nil {
			if selectionDeferred(ctx, err) {
				outage = err
			}
			continue
		}
		if r.opts.Runner != nil && r.opts.Runner.Boundary != nil {
			b := r.opts.Runner.Boundary
			key := execution.Item(r.opts.Setting.Workspace, m.person, work.kind, work.subject)
			for _, item := range append([]execution.Reservation{{Key: key}}, work.additional...) {
				paused, err := b.Instructions.Paused(item.Key)
				if err != nil {
					return nil, false, err
				}
				if paused && !item.IgnorePause || source != "manual" && b.HasWork(item.Key) {
					continue candidates
				}
			}
		}
		if task.TriggerReason == "pull_request_review_limit" {
			if err := m.reviewLimit(ctx, r, task); err != nil {
				outage = err
			}
			continue
		}
		limited := !task.Repair && source != "manual" && task.TriggerReason == "ready_lane"
		if limited {
			if rateLimited {
				continue
			}
			reason, err := m.ticketWait(ctx, r, task.URL)
			if err != nil {
				r.opts.Setting.Log.Warn("cannot check ticket limits", "person", m.person, "error", err)
				if selectionDeferred(ctx, err) {
					outage = err
				}
				continue
			}
			if reason != "" {
				rateLimited = reason == "rate_limited"
				continue
			}
		}
		return &selectedTask{Task: task, work: work, limited: limited}, i == len(all)-1, nil
	}
	return nil, true, outage
}

func selectionDeferred(ctx context.Context, err error) bool {
	service, ok := errors.AsType[*base.ServiceError](err)
	return ctx.Err() != nil || ok && service.IsUnavailable()
}

func (m *member) selectionFailed(ctx context.Context, r *running, source string, err error) outcome {
	r.opts.Setting.Log.Warn("could not select work", "person", m.person, "error", err)
	trace := observability.OpenTrace(r.opts.Setting.Recorder.Diagnostics(r.opts.Setting.Workspace), source).
		Attribute("service_run_id", r.id)
	refusal, _ := observability.RunCommand(ctx, trace, TicketCommand, m.person, func(context.Context) (*commands.Refusal, error) {
		return r.opts.Runner.SelectionFailure(r.opts.Setting, m.language, err)
	})
	if selectionDeferred(ctx, err) {
		return deferred
	}
	if source == "scheduled" {
		m.scheduledResult(ctx, r, TicketCommand, nil, trace.ID(), refusal, failed)
	}
	return failed
}

func (m *member) reviewLimit(ctx context.Context, r *running, task *branvil.Task) error {
	trace := observability.OpenTrace(r.opts.Setting.Recorder.Diagnostics(r.opts.Setting.Workspace), "review_limit").
		Person(m.person).Command("pull_request_review_limit").Attribute("target.url", task.URL).Attribute("target.kind", "pull_request")
	count := uint32(0)
	if task.ReviewRounds != nil {
		count = *task.ReviewRounds
	}
	payload := map[string]any{"run_id": trace.ID(), "count": count,
		"pull_request": map[string]any{"url": task.URL, "label": task.Label, "title": task.Title}}
	started := base.FormatRFC3339(r.opts.Setting.Now().UTC())
	var outage error
	trace.ReviewLimit(payload, func() {
		changed, err := m.code.ConvertPullToDraft(ctx, task.URL)
		if !changed && err == nil {
			return
		}
		key, reason := "review_limit_reached", base.ReasonReviewLimit
		if err != nil {
			if selectionDeferred(ctx, err) {
				outage = err
				trace.Event("review_limit.deferred", payload)
				return
			}
			key, reason = "review_limit_draft_failed", base.ReasonFailed
		}
		status, _ := base.NewWorkflowStatus(base.WorkflowStatusFields{Reason: reason, PersonID: m.person, RunID: trace.ID(), Subject: task.URL})
		body := base.T(m.language, "integrations.pull_request_patrol."+key, "count", fmt.Sprint(count))
		notice, err := m.code.CommentPull(ctx, task.URL, body, &status)
		comment := ""
		if err != nil {
			r.opts.Setting.Log.Warn("cannot report review limit", "error", err)
		} else if notice.View != nil {
			comment = notice.View.URL
		}
		if changed {
			draft := map[string]any{"action": "draft", "reason": "review_limit", "count": count, "run_id": trace.ID(), "pull_request": payload["pull_request"], "comment_url": comment}
			trace.Event("review_limit.drafted", draft)
			setting := r.opts.Setting
			record := trace.Correlation()
			record["type"], record["payload"], record["timestamp"] = "review_limit.drafted", draft, base.FormatRFC3339(setting.Now().UTC())
			if err := base.NewSharedWrites(setting.IdentityRoot, setting.Workspace).Transaction(func(writer *base.Writer) error {
				_, err := observability.OpenActivityEvents(setting.Workspace).Record(writer, record, observability.Redactor{})
				return err
			}); err != nil {
				setting.Log.Warn("cannot record review limit activity", "error", err)
			}
		}
		if reason == base.ReasonFailed {
			setting := r.opts.Setting
			finished := base.FormatRFC3339(setting.Now().UTC())
			hold := map[string]any{"target": map[string]any{"kind": "pull_request", "url": task.URL}, "status": status.Payload(), "url": comment}
			record := observability.RunRecord{
				RunID: trace.ID(), WorkKind: "pull_request_review", WorkIdentity: observability.WorkIdentity{"pull_request_url": task.URL},
				ExecutionMode: observability.Autonomous, MemberID: m.person, DeviceID: setting.InstanceID,
				Source: "review_limit", StartedAt: started, FinishedAt: &finished, Status: observability.Failed,
			}
			if err := base.NewSharedWrites(setting.IdentityRoot, setting.Workspace).Transaction(func(w *base.Writer) error {
				_, err := observability.OpenRunStore(setting.Workspace).Append(w, record, map[string]any{"kind": "evidence", "evidence_type": "work_held", "payload": hold}, finished, observability.Redactor{})
				return err
			}); err != nil {
				setting.Log.Warn("cannot record review limit hold", "error", err)
			}
		}
		m.notify(ctx, r, task, nil, workNotice{source: "review_limit", id: trace.ID(), reason: string(reason), comment: comment, body: body})
	})
	return outage
}
