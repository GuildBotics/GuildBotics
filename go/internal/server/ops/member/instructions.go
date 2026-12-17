package member

import (
	"slices"
	"strings"
	"time"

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
