package member

import (
	"context"
	"crypto/rand"
	"slices"
	"strings"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/integrations"
	capability "guildbotics/go/internal/member"
	"guildbotics/go/internal/server/ops/chat"
	"guildbotics/go/internal/server/ops/execution"
)

func (s *session) forward(owner, kind, url string, refusal error) error {
	if s.invocation == nil || s.invocation.ChatSubject == nil || kind == "branch" {
		return refusal
	}
	if err := s.ensureCurrent(); err != nil {
		return err
	}
	_, items, err := s.chatSnapshot()
	if err != nil {
		return err
	}
	subject := s.invocation.ChatSubject
	_, queue, err := (chat.Store{Writes: s.writes}).ReadQueue(subject.Service, s.person.PersonID, subject.ChannelID)
	if err != nil {
		return err
	}
	ids := map[string]bool{}
	for _, v := range items {
		k, p := evidence(v)
		if k == "chat_batch" || k == "chat_updates" {
			list, _ := p["event_ids"].([]any)
			for _, id := range list {
				if event, ok := id.(string); ok {
					ids[event] = true
				}
			}
		}
	}
	action := ""
	if s.command.Name == "task pause" || s.command.Name == "task resume" {
		action = strings.TrimPrefix(s.command.Name, "task ")
	}
	// Only the team instructs a run, and only its person stops or resumes
	// one: a post by anyone else stays something to read.
	accounts, err := s.accounts(subject.Service, action != "")
	if err != nil {
		return err
	}
	var batch []execution.Instruction
	rows, _ := queue["events"].([]any)
	for _, v := range rows {
		row := asObject(v)
		id := textAt(row, "event_id")
		if !ids[id] || textAt(row, "thread_id") != subject.ThreadID || row["is_bot_message"] == true || textAt(row, "author_id") == subject.SelfUserID || row["status"] != nil {
			continue
		}
		if !slices.Contains(accounts, textAt(row, "author_id")) || action != "" && id != s.command.Text("event-id") {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, textAt(row, "occurred_at"))
		if err != nil {
			return err
		}
		batch = append(batch, execution.Instruction{
			Action: action, SourceRun: s.invocation.RunID, Owner: owner, Kind: kind, URL: url,
			Receiver: s.person.PersonID, Service: subject.Service, Channel: subject.ChannelID, Thread: subject.ThreadID,
			Event: id, Author: textAt(row, "author_id"),
			Position: integrations.MessagePosition(at, textAt(row, "message_id")), Text: s.mask.Local(textAt(row, "text")).(string),
		})
	}
	if len(batch) == 0 {
		return refusal
	}
	if err := s.checkAgentActive(owner); err != nil {
		return err
	}
	agent := slices.ContainsFunc(s.people, func(p map[string]any) bool {
		return strings.EqualFold(textAt(p, "person_id"), owner) && textAt(p, "person_type") == "agent"
	})
	if !agent && action != "" {
		return capability.Refusal("cli.member.instruction_human", "url", url)
	}
	if err := s.service.Boundary.Instructions.Enqueue(s.service.Workspace, batch, func(rows []execution.Instruction) error {
		return s.appendEvidence("work_instruction", execution.InstructionEvidence(rows))
	}); err != nil {
		return err
	}
	if !agent {
		return capability.Refusal("cli.member.instruction_human", "url", url)
	}
	if action != "" {
		return nil
	}
	paused, err := s.service.Boundary.Instructions.Paused(execution.Item(s.service.Workspace, owner, kind, url))
	if err != nil {
		return err
	}
	if paused {
		return capability.Refusal("cli.member.instruction_paused", "url", url)
	}
	if s.command.Name == "task forward" {
		return nil
	}
	return capability.Refusal("cli.member.instruction_sent", "person", owner, "url", url)
}

// accounts are the chat accounts whose posts instruct the team, or, for
// person, only that of the person it works for.
func (s *session) accounts(service string, person bool) ([]string, error) {
	humans, err := config.Humans(s.service.IdentityRoot, "")
	if err != nil {
		return nil, err
	}
	var accounts []string
	for _, p := range s.people {
		kind := textAt(p, "person_type")
		if person && kind != "human" || !config.Instructs(kind, humans) {
			continue
		}
		if account := s.serviceAccount(p, service); account != "" {
			accounts = append(accounts, account)
		}
	}
	return accounts, nil
}

// readable is why the run may not read what authors wrote: one is not of the
// team, and the person did not allow its AI CLI tool to read others' posts.
func (s *session) readable(service string, authors []string) error {
	if s.invocation == nil || s.invocation.ReadsOthers == nil {
		return nil
	}
	refused := s.invocation.ReadsOthers()
	if refused == nil {
		return nil
	}
	accounts, err := s.accounts(service, false)
	if err != nil {
		return err
	}
	subject := s.invocation.ChatSubject
	if slices.ContainsFunc(authors, func(author string) bool {
		return (subject == nil || author != subject.SelfUserID) && !slices.Contains(accounts, author)
	}) {
		return capability.Refusal("cli.member.chat_others", "reason", environment.Spoken(refused, s.language))
	}
	return nil
}

func (s *session) controlWork() (answer, error) {
	p := s.command
	url, kind, owner := p.Text("url"), p.Text("kind"), s.person.PersonID
	refusal := capability.Refusal("cli.member.owner_event")
	explicit := p.Name == "task forward"
	if explicit {
		refusal = capability.Refusal("cli.member.forward_event")
	}
	if s.invocation == nil || s.invocation.ChatSubject == nil || s.service.Boundary == nil {
		return answer{}, refusal
	}
	tickets, err := s.agent("ticket_service")
	if err != nil {
		return answer{}, err
	}
	defer tickets.Close()
	if kind == "ticket" {
		t, err := tickets.TicketView(s.ctx, url)
		if err != nil {
			return answer{}, err
		}
		if t.Assignee == nil || t.State != "open" {
			if explicit {
				return answer{}, capability.Refusal("cli.member.forward_inactive", "url", url)
			}
			return answer{}, capability.Refusal("cli.member.work_owner", "url", url)
		}
		owner, url = t.Assignee.Name, t.URL
	} else {
		code, err := s.agent("code_hosting_service")
		if err != nil {
			return answer{}, err
		}
		defer code.Close()
		pr, err := code.PullView(s.ctx, url)
		if err != nil {
			return answer{}, err
		}
		if explicit && pr.State != "open" {
			return answer{}, capability.Refusal("cli.member.forward_inactive", "url", url)
		}
		url = pr.URL
		if kind == "pull_request" {
			owner = pr.Author
			kind, url, err = execution.PullWork(s.ctx, code, tickets, url, owner)
			if err != nil {
				return answer{}, err
			}
		}
	}
	if explicit {
		busy, err := s.unfinished(owner, kind, url)
		if err != nil {
			return answer{}, err
		}
		if !busy {
			return answer{}, capability.Refusal("cli.member.forward_inactive", "url", url)
		}
	}
	if err := s.forward(owner, kind, url, refusal); err != nil {
		return answer{}, err
	}
	return answer{payload: map[string]any{"url": url, "kind": kind, "owner": owner, "action": p.Name}}, nil
}

func (s *session) instruct() (answer, error) {
	if s.invocation != nil {
		return answer{}, capability.Refusal("cli.member.instruct_interactive_only")
	}
	issue, pull := s.command.Text("issue-url"), s.command.Text("pr-url")
	if (issue == "") == (pull == "") {
		return answer{}, capability.Refusal("cli.member.instruct_target")
	}
	person := s.person.PersonID
	if err := s.checkAgentActive(person); err != nil {
		return answer{}, err
	}
	tickets, err := s.agent("ticket_service")
	if err != nil {
		return answer{}, err
	}
	defer tickets.Close()
	var kind, url string
	if issue != "" {
		t, err := tickets.TicketView(s.ctx, issue)
		if err != nil {
			return answer{}, err
		}
		kind, url = "ticket_mention", t.URL
		if t.Assignee != nil && strings.EqualFold(t.Assignee.Name, person) {
			kind = "ticket"
		}
	} else {
		code, err := s.agent("code_hosting_service")
		if err != nil {
			return answer{}, err
		}
		defer code.Close()
		p, err := code.PullView(s.ctx, pull)
		if err != nil {
			return answer{}, err
		}
		kind, url = "pull_request_review", p.URL
		if strings.EqualFold(p.Author, person) {
			kind, url, err = execution.PullWork(s.ctx, code, tickets, p.URL, person)
			if err != nil {
				return answer{}, err
			}
		}
	}
	id := rand.Text()
	i := execution.Instruction{Owner: person, Kind: kind, URL: url, Receiver: person, Service: "member", Event: id, Position: integrations.MessagePosition(s.service.Now(), id), Text: s.mask.Local(*s.body).(string)}
	requestCtx := s.ctx
	if !s.service.InstructionDeadline.IsZero() {
		var cancel context.CancelFunc
		requestCtx, cancel = context.WithDeadline(s.ctx, s.service.InstructionDeadline)
		defer cancel()
	}
	status, run, err := s.sendInstruction(requestCtx, i)
	if err != nil {
		return answer{}, err
	}
	result := map[string]any{"work_kind": kind, "url": url, "status": status, "run_id": run, "message": base.T(s.language, "cli.member.instruct_"+status, "url", url)}
	if run == "" {
		result["status"] = "not_started"
		result["reason"] = status
	}
	return answer{payload: result}, nil
}

func (s *session) sendInstruction(ctx context.Context, i execution.Instruction) (string, string, error) {
	root := s.service.Workspace
	key := i.Work(root)
	q := &s.service.Boundary.Instructions
	if paused, err := q.Paused(key); err != nil || paused {
		return "paused", "", err
	}
	status, run, err := s.service.Offer(ctx, root, i)
	if status == "" && err == nil {
		status, run, err = s.service.Instruct(ctx, root, i)
	}
	// A pause can race with the offer or admission. Never suggest resending
	// an instruction already taken by a turn, even if its ack is pending.
	if run == "" && err == nil {
		if paused, err := q.Paused(key); err != nil || paused {
			return "paused", "", err
		}
	}
	return status, run, err
}
