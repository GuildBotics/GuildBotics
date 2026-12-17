package member

import (
	"encoding/json/v2"
	"errors"
	"io/fs"
	"os"
	"slices"
	"strings"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/integrations"
	capability "guildbotics/go/internal/member"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/server/ops/chat"
	"guildbotics/go/internal/server/ops/membergit"
	"guildbotics/go/internal/wire"
)

func chatSubjectID(subject *wire.ChatSubject) string {
	return strings.Join([]string{subject.Service, subject.ChannelID, subject.ThreadID, subject.EventID}, ":")
}

// receiverKey keeps the same JSON code points and separators as the local
// heartbeat writer used by the Rust host.
func receiverKey(service, person, channel string) string {
	return membergit.Digest(service, person, channel)
}

func readLocalRecord(path string) (map[string]any, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var record map[string]any
	err = json.Unmarshal(raw, &record)
	return record, err
}

func (s *session) chatSnapshot() (observability.RunRecord, []any, error) {
	var none observability.RunRecord
	invalid := capability.Refusal("cli.member.chat_updates.invalid_run")
	if s.invocation == nil || s.invocation.ChatSubject == nil {
		return none, nil, invalid
	}
	record, err := s.snapshot()
	if err != nil {
		return none, nil, invalid
	}
	for i, item := range slices.Backward(record.ProviderEvidence) {
		if kind, _ := evidence(item); kind == "chat_batch" {
			return record, record.ProviderEvidence[i:], nil
		}
	}
	return none, nil, invalid
}

func (s *session) receiverState() string {
	subject := s.invocation.ChatSubject
	return NewReceiverHeartbeat(s.service.Workspace).State(subject.Service, s.person.PersonID, subject.ChannelID, s.service.Now())
}

func (s *session) pendingChat(items []any) ([]map[string]any, error) {
	subject := s.invocation.ChatSubject
	store := chat.Store{Writes: &base.SharedWrites{Workspace: s.service.Workspace}}
	cursor, queue, err := store.ReadQueue(subject.Service, s.person.PersonID, subject.ChannelID)
	if err != nil {
		return nil, capability.Refusal("cli.member.chat_updates.invalid_queue")
	}
	skip := map[string]bool{}
	add := func(v any) {
		ids, _ := v.([]any)
		for _, id := range ids {
			if id, ok := id.(string); ok {
				skip[id] = true
			}
		}
	}
	add(cursor["processed_event_ids"])
	for _, item := range items {
		if kind, payload := evidence(item); kind == "chat_batch" || kind == "chat_updates" {
			add(payload["event_ids"])
		}
	}
	pending := []map[string]any{}
	rows, _ := queue["events"].([]any)
	for _, raw := range rows {
		row := asObject(raw)
		event := textAt(row, "event_id")
		timestamp := textAt(row, "occurred_at")
		if row == nil || event == "" || timestamp == "" || textAt(row, "message_id") == "" || textAt(row, "thread_id") == "" {
			return nil, capability.Refusal("cli.member.chat_updates.invalid_queue")
		}
		if textAt(row, "thread_id") != subject.ThreadID || skip[event] || textAt(row, "author_id") == subject.SelfUserID || row["status"] != nil {
			continue
		}
		if _, exists := row["channel_id"]; !exists {
			row["channel_id"] = subject.ChannelID
		}
		if row["text"] == nil {
			row["text"] = ""
		}
		delete(row, "status")
		pending = append(pending, row)
	}
	slices.SortStableFunc(pending, func(a, b map[string]any) int {
		left, _ := time.Parse(time.RFC3339Nano, textAt(a, "occurred_at"))
		right, _ := time.Parse(time.RFC3339Nano, textAt(b, "occurred_at"))
		return strings.Compare(integrations.MessagePosition(left, textAt(a, "message_id")), integrations.MessagePosition(right, textAt(b, "message_id")))
	})
	return pending, nil
}

func (s *session) ensureCurrent() error {
	if s.invocation == nil || s.invocation.ChatSubject == nil {
		return nil
	}
	_, items, err := s.chatSnapshot()
	if err != nil {
		return err
	}
	reason := ""
	switch state := s.receiverState(); {
	case state == "catching_up":
		reason = "catching_up"
	case state != "ready":
		reason = "unavailable"
	case !slices.ContainsFunc(items, func(item any) bool { kind, _ := evidence(item); return kind == "chat_updates" }):
		reason = "not_checked"
	default:
		pending, err := s.pendingChat(items)
		if err != nil {
			return err
		}
		if len(pending) > 0 {
			reason = "new_messages"
		}
	}
	if reason != "" {
		return capability.Refusal("cli.member.chat_updates.required", "person", s.person.PersonID, "reason", base.T(s.language, "cli.member.chat_updates."+reason))
	}
	return nil
}

func (s *session) chatUpdates() (answer, error) {
	_, items, err := s.chatSnapshot()
	if err != nil {
		return answer{}, err
	}
	inv, subject := s.invocation, s.invocation.ChatSubject
	state := s.receiverState()
	output := map[string]any{"run_id": inv.RunID, "service": subject.Service, "channel_id": subject.ChannelID, "thread_id": subject.ThreadID,
		"status": state, "messages": []any{}}
	if state != "ready" {
		output["reason"] = base.T(s.language, "cli.member.chat_updates."+state)
		return answer{payload: output}, nil
	}
	events, err := s.pendingChat(items)
	if err != nil {
		return answer{}, err
	}
	delivered := make([]any, 0, len(events))
	for _, event := range events {
		delivered = append(delivered, event["event_id"])
	}
	if err := s.appendEvidence("chat_updates", map[string]any{"event_ids": delivered}); err != nil {
		return answer{}, err
	}
	output["messages"], output["status"] = events, "up_to_date"
	if len(events) > 0 {
		output["status"] = "new_messages"
	}
	return answer{payload: output}, nil
}

// CompletedChatEvents proves which events a completed chat turn consumed.
// A later batch replaces an earlier one. New input delivered by an update
// is only consumed after a subsequent external action.
func CompletedChatEvents(items []any, status observability.Completion) []string {
	var batch, updates, handled []string
	add := func(kept []string, ids []string) []string {
		for _, id := range ids {
			if !slices.Contains(kept, id) {
				kept = append(kept, id)
			}
		}
		return kept
	}
	for _, item := range items {
		kind, payload := evidence(item)
		switch kind {
		case "chat_batch", "chat_updates":
			var ids []string
			list, _ := payload["event_ids"].([]any)
			for _, raw := range list {
				if id, ok := raw.(string); ok {
					ids = append(ids, id)
				}
			}
			if kind == "chat_batch" {
				batch, updates, handled = ids, nil, nil
			} else {
				updates = add(updates, ids)
			}
		case "work_instruction", "chat_post", "chat_reply", "chat_reaction", "issue_comment", "pr_comment", "pr_review", "pr_review_comment", "pr_reply",
			"reaction_add", "pr_create", "pr_update", "git_publish", "git_push", "issue_create", "issue_update":
			handled = add(handled, updates)
		}
	}
	if status == observability.Done || status == observability.Asking || status == observability.AwaitingChecks {
		batch = add(batch, handled)
	}
	return batch
}
