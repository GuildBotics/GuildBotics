package scheduler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/server/ops/commands"
)

// Keep the sampled time and the oldest unsettled slot, including while a
// command is running. Restart coalesces all missed slots of a command line.
type schedulePoint struct {
	Rule     string    `json:"rule"`
	Boundary time.Time `json:"boundary"`
	Due      time.Time `json:"due"`
	Executed bool      `json:"executed"`
	Pending  time.Time `json:"pending,omitzero"`
}

type scheduleState struct {
	Rules  []schedulePoint `json:"rules"`
	Failed map[string]bool `json:"failed"`
}

func schedulePath(workspace, person string) string {
	return filepath.Join(workspace, ".guildbotics", "local", "schedules", person+".json")
}

// Never copy arguments into the checkpoint.
func scheduleKey(value string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(value)))
}

func readSchedules(data []byte) (scheduleState, error) {
	var state scheduleState
	if err := json.Unmarshal(data, &state, json.RejectUnknownMembers(true)); err != nil {
		return state, err
	}
	if state.Rules == nil || state.Failed == nil {
		return state, errors.New("invalid schedule state")
	}
	for _, p := range state.Rules {
		if p.Rule == "" || p.Boundary.IsZero() || p.Due.IsZero() {
			return state, errors.New("invalid schedule time")
		}
	}
	return state, nil
}

// CheckSchedules validates a member's saved scheduler state without starting it.
func CheckSchedules(data []byte) error {
	_, err := readSchedules(data)
	return err
}

func (m *member) restoreSchedules(workspace string, now time.Time) error {
	path := schedulePath(workspace, m.person)
	data, present, err := base.WorkspaceArea(workspace).ReadIfPresent(path)
	if err != nil {
		return err
	}
	if present {
		state, err := readSchedules(data)
		if err != nil {
			return base.RecordDecodeError(m.language, path, err)
		}
		m.savedSchedules, m.failedCommands = data, state.Failed
		previous := make(map[string][]schedulePoint)
		for _, p := range state.Rules {
			previous[p.Rule] = append(previous[p.Rule], p)
		}
		queued := make(map[string]*pendingSchedule)
		for _, s := range m.scheduled {
			matches := previous[s.key]
			if len(matches) == 0 {
				continue
			}
			p := matches[0]
			previous[s.key] = matches[1:]
			s.boundary, s.due, s.executed = p.Boundary, p.Due, p.Executed
			missed, err := s.ready(now)
			if err != nil {
				return err
			}
			// Skip the rest of the elapsed interval in one step. A random
			// draw can precede its future boundary and already be covered.
			if missed && !s.boundary.After(now) {
				if err := s.advance(now); err != nil {
					return err
				}
				s.executed = !s.due.After(now)
			}
			if missed || !p.Pending.IsZero() {
				if pending := queued[s.line]; pending != nil {
					pending.include(s)
					continue
				}
				at := p.Pending
				if at.IsZero() {
					at = now
				}
				queued[s.line] = m.enqueue(s, at)
			}
		}
	}
	return m.saveSchedules(workspace)
}

func (m *member) enqueue(s *scheduled, at time.Time) *pendingSchedule {
	p := &pendingSchedule{line: s.line, at: at, readyAt: at}
	p.include(s)
	m.pending = append(m.pending, p)
	return p
}

// A catch-up survives editing one rule while another still needs it.
func (p *pendingSchedule) include(s *scheduled) {
	p.rules = append(p.rules, s)
	s.unsettled = append(s.unsettled, p.at)
}

func (p *pendingSchedule) retained(schedules []*scheduled) bool {
	return slices.ContainsFunc(p.rules, func(s *scheduled) bool { return slices.Contains(schedules, s) })
}

func (m *member) saveSchedules(workspace string) error {
	if len(m.scheduled) == 0 && len(m.savedSchedules) == 0 {
		return nil
	}
	state := scheduleState{Failed: m.failedCommands}
	for _, s := range m.scheduled {
		point := schedulePoint{Rule: s.key, Boundary: s.boundary, Due: s.due, Executed: s.executed}
		if len(s.unsettled) > 0 {
			point.Pending = s.unsettled[0]
		}
		state.Rules = append(state.Rules, point)
	}
	data, err := json.Marshal(state, json.Deterministic(true))
	if err != nil || bytes.Equal(data, m.savedSchedules) {
		return err
	}
	if err = base.WorkspaceArea(workspace).Write(schedulePath(workspace, m.person), data); err == nil {
		m.savedSchedules = data
	}
	return err
}

func (m *member) checkpoint(r *running) {
	if err := m.saveSchedules(r.opts.Setting.Workspace); err != nil {
		r.opts.Setting.Log.Warn("cannot save scheduled work", "person", m.person, "error", err)
	}
}

func (m *member) finishSchedule(r *running, pending *pendingSchedule, result outcome) {
	if (result == deferred || result == failedRepair) && pending.retained(m.scheduled) {
		// Retry the same occurrence even if the schedule advanced while it ran.
		pending.readyAt = wallTime(r.opts.Setting.Now().Local()).Truncate(time.Minute).Add(time.Minute)
		m.pending = append(m.pending, pending)
		return
	}
	for _, s := range pending.rules {
		s.unsettled = slices.DeleteFunc(s.unsettled, func(at time.Time) bool { return at.Equal(pending.at) })
	}
	m.checkpoint(r)
}

func (m *member) notifyWorkerStop(ctx context.Context, r *running) {
	if r.opts.Host == nil {
		return
	}
	mask, _ := r.opts.Runner.NotificationMask(r.opts.Setting, nil)
	m.tellOwner(ctx, r, mask, branvil.OwnerNotice{
		Kind:  branvil.NoticeAutomation,
		Title: base.T(r.ownerLanguage(), "drivers.task_scheduler.worker_stopped", "name", m.name, "count", strconv.Itoa(int(r.settings.ErrorLimit)))})
}

// ownerLanguage is the language of what the owner is told, which need not be
// the team's.
func (r *running) ownerLanguage() string {
	language, err := r.opts.Host.Layout.OwnerLanguage()
	if err != nil {
		r.opts.Setting.Log.Warn("cannot read the owner's language", "error", err)
	}
	return language
}

// workspaceName is the name of the workspace on the Hub.
func (r *running) workspaceName() string {
	name, err := r.opts.Host.AgentWorkspace(r.opts.Setting.Workspace)
	if err != nil {
		r.opts.Setting.Log.Warn("cannot resolve notification workspace", "error", err)
	}
	return name
}

// tellOwner notifies the owner without the secrets in the notice, and reports
// whether nothing is left to deliver.
func (m *member) tellOwner(ctx context.Context, r *running, mask observability.Redactor, n branvil.OwnerNotice) bool {
	n.Workspace = r.workspaceName()
	for _, text := range []*string{&n.Title, &n.URL, &n.Body} {
		*text = mask.Local(*text).(string)
	}
	err := r.opts.Host.Notify(ctx, n)
	if err != nil {
		r.opts.Setting.Log.Warn("owner notification failed", "person", m.person, "error", err)
	}
	return err == nil
}

func (m *member) scheduledResult(ctx context.Context, r *running, name string, started *commands.Started, id string, refusal *commands.Refusal, result outcome) {
	key := scheduleKey(name)
	if result == succeeded && refusal == nil {
		delete(m.failedCommands, key)
	}
	if result != failed || refusal == nil || m.failedCommands[key] || r.opts.Host == nil {
		return
	}
	if m.failedCommands == nil {
		m.failedCommands = make(map[string]bool)
	}
	title, link := m.scheduledFailure(r, name, id, refusal)
	mask, _ := r.opts.Runner.NotificationMask(r.opts.Setting, started)
	// False is a failure the owner has on the screen but not yet on the webhook.
	_, kept := m.failedCommands[key]
	m.failedCommands[key] = m.tellOwner(ctx, r, mask, branvil.OwnerNotice{Kind: branvil.NoticeAutomation,
		Key: "scheduled_failure:" + r.opts.Setting.Workspace + ":" + m.person + ":" + key, Again: !kept, Title: title, URL: link})
}

// scheduledFailure is the headline of a failed scheduled command and the link
// to its execution.
func (m *member) scheduledFailure(r *running, name, id string, refusal *commands.Refusal) (string, string) {
	link := r.opts.Host.BaseURL
	if ws := r.workspaceName(); ws != "" {
		link += "/workspaces/" + url.PathEscape(ws)
	}
	link += "/diagnostics?tab=executions"
	if id != "" {
		link += "&trace_id=" + url.QueryEscape(id)
	}
	// A misquoted command line may have put arguments in the first word.
	if fields := strings.Fields(name); len(fields) > 0 {
		name = fields[0]
	}
	return base.T(r.ownerLanguage(), "drivers.task_scheduler.scheduled_failed", "name", m.name, "command", name, "kind", refusal.Code), link
}
