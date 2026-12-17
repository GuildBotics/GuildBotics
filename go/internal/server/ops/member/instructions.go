package member

import (
	"context"
	"crypto/rand"
	"slices"
	"strings"
	"time"

	"guildbotics/go/internal/base"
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
	var batch []execution.Instruction
	rows, _ := queue["events"].([]any)
	for _, v := range rows {
		row := asObject(v)
		id := textAt(row, "event_id")
		if !ids[id] || textAt(row, "thread_id") != subject.ThreadID || row["is_bot_message"] == true || textAt(row, "author_id") == subject.SelfUserID || row["status"] != nil {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, textAt(row, "occurred_at"))
		if err != nil {
			return err
		}
		batch = append(batch, execution.Instruction{
			SourceRun: s.invocation.RunID, Owner: owner, Kind: kind, URL: url,
			Receiver: s.person.PersonID, Service: subject.Service, Channel: subject.ChannelID, Thread: subject.ThreadID,
			Event: id, Author: textAt(row, "author_id"),
			Position: integrations.MessagePosition(at, textAt(row, "message_id")), Text: s.mask.Local(textAt(row, "text")).(string),
		})
	}
	if len(batch) == 0 {
		return refusal
	}
	if err := s.service.Boundary.Instructions.Enqueue(s.service.Workspace, batch, func(rows []execution.Instruction) error {
		return s.appendEvidence("work_instruction", execution.InstructionEvidence(rows))
	}); err != nil {
		return err
	}
	if !slices.ContainsFunc(s.people, func(p map[string]any) bool {
		return strings.EqualFold(textAt(p, "person_id"), owner) && textAt(p, "person_type") == "agent"
	}) {
		return capability.Refusal("cli.member.instruction_human", "url", url)
	}
	return capability.Refusal("cli.member.instruction_sent", "person", owner, "url", url)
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
				return answer{}, workError(err, pull)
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
	status, run, err := s.service.Offer(requestCtx, s.service.Workspace, i)
	if status == "" && err == nil {
		status, run, err = s.service.Instruct(requestCtx, s.service.Workspace, i)
	}
	if err != nil {
		return answer{}, err
	}
	result := map[string]any{"work_kind": kind, "url": url, "status": status, "run_id": run, "message": base.T(s.language, "cli.member.instruct_"+status)}
	if run == "" {
		result["status"] = "not_started"
		result["reason"] = status
	}
	return answer{payload: result}, nil
}
