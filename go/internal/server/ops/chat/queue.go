package chat

import (
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/integrations"
)

const queueLimit = 500

func (s Store) channelFiles(service, person, channel string) (string, string, error) {
	root, err := s.root(service, person, false)
	if err != nil {
		return "", "", err
	}
	name, err := segment(channel)
	if err != nil {
		return "", "", err
	}
	return filepath.Join(root, "channels", name+".json"), filepath.Join(root, "pending_events", name+".json"), nil
}

func recordText(row map[string]any, key string) string {
	value, _ := row[key].(string)
	return value
}

func queuedRows(record map[string]any) ([]map[string]any, error) {
	rows, ok := record["events"].([]any)
	if !ok && record["events"] != nil {
		return nil, errors.New("invalid chat queue events")
	}
	result := make([]map[string]any, 0, len(rows))
	for _, raw := range rows {
		row, ok := raw.(map[string]any)
		_, err := time.Parse(time.RFC3339Nano, recordText(row, "occurred_at"))
		if !ok || err != nil || recordText(row, "event_id") == "" || recordText(row, "message_id") == "" || recordText(row, "thread_id") == "" {
			return nil, errors.New("invalid pending event")
		}
		if status := row["status"]; status != nil {
			fields, ok := status.(map[string]any)
			if !ok {
				return nil, errors.New("invalid pending event status")
			}
			status := maps.Clone(fields)
			status["kind"] = "workflow_error"
			raw, err := base.EncodeJSON(status)
			if _, valid := base.WorkflowStatusFromPayload(raw); err != nil || !valid {
				return nil, errors.New("invalid pending event status")
			}
		}
		result = append(result, row)
	}
	return result, nil
}

func processed(record map[string]any) []string {
	raw, _ := record["processed_event_ids"].([]any)
	ids := make([]string, 0, len(raw))
	for _, item := range raw {
		if id, ok := item.(string); ok && id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

func position(row map[string]any) string {
	at, _ := time.Parse(time.RFC3339Nano, recordText(row, "occurred_at"))
	return integrations.MessagePosition(at, recordText(row, "message_id"))
}

func (s Store) receive(service, person string, event integrations.ChatEvent, participation string) error {
	cursorPath, queuePath, err := s.channelFiles(service, person, event.ChannelID)
	if err != nil {
		return err
	}
	if event.EventID == "" || event.MessageID == "" || event.ThreadID == "" || event.OccurredAt.IsZero() {
		return errors.New("invalid chat event")
	}
	return s.Writes.Transaction(func(w *base.Writer) error {
		cursor, err := s.readRecord(cursorPath)
		if err != nil {
			return err
		}
		if slices.Contains(processed(cursor), event.EventID) {
			return nil
		}
		queue, err := s.readRecord(queuePath)
		if err != nil {
			return err
		}
		rows, err := queuedRows(queue)
		if err != nil {
			return err
		}
		if event.Status != nil {
			return acknowledge(w, cursorPath, queuePath, cursor, queue, rows, []string{event.EventID})
		}
		current := map[string]any{"attempt_count": 0, "max_attempts": 5, "next_attempt_at": nil, "run_id": "", "last_error_category": "", "wake_cursor": ""}
		index := slices.IndexFunc(rows, func(row map[string]any) bool { return recordText(row, "event_id") == event.EventID })
		if index >= 0 {
			current = rows[index]
		}
		if err := base.DecodeJSON(event.Payload(), &current); err != nil {
			return err
		}
		current["chat_participation"] = participation
		current["status"] = nil
		if index >= 0 {
			rows[index] = current
		} else {
			rows = append(rows, current)
		}
		slices.SortStableFunc(rows, func(a, b map[string]any) int { return strings.Compare(position(a), position(b)) })
		queue["events"] = rows[max(0, len(rows)-queueLimit):]
		return writeRecord(w, queuePath, queue)
	})
}

func acknowledge(w *base.Writer, cursorPath, queuePath string, cursor, queue map[string]any, rows []map[string]any, ids []string) error {
	history := processed(cursor)
	for _, id := range ids {
		if !slices.Contains(history, id) {
			history = append(history, id)
		}
	}
	cursor["processed_event_ids"] = history[max(0, len(history)-queueLimit):]
	if err := writeRecord(w, cursorPath, cursor); err != nil {
		return err
	}
	remaining := slices.DeleteFunc(rows, func(row map[string]any) bool { return slices.Contains(ids, recordText(row, "event_id")) })
	if len(remaining) == 0 {
		return w.Delete(queuePath)
	}
	queue["events"] = remaining
	return writeRecord(w, queuePath, queue)
}

func (s Store) settle(service, person, channel string, ids []string, patch map[string]any) error {
	cursorPath, queuePath, err := s.channelFiles(service, person, channel)
	if err != nil {
		return err
	}
	return s.Writes.Transaction(func(w *base.Writer) error {
		cursor, err := s.readRecord(cursorPath)
		if err != nil {
			return err
		}
		queue, err := s.readRecord(queuePath)
		if err != nil {
			return err
		}
		rows, err := queuedRows(queue)
		if err != nil {
			return err
		}
		if patch == nil {
			return acknowledge(w, cursorPath, queuePath, cursor, queue, rows, ids)
		}
		index := slices.IndexFunc(rows, func(row map[string]any) bool { return recordText(row, "event_id") == ids[0] })
		if index < 0 {
			return nil
		}
		maps.Copy(rows[index], patch)
		queue["events"] = rows
		return writeRecord(w, queuePath, queue)
	})
}

// PendingMentions returns the threads with unprocessed input addressed to account.
func (s Store) PendingMentions(service, person string, account func() string, channel string) (map[string]bool, error) {
	cursor, queue, err := s.ReadQueue(service, person, channel)
	if err != nil {
		return nil, err
	}
	rows, err := queuedRows(queue)
	if err != nil {
		return nil, err
	}
	done := processed(cursor)
	threads := map[string]bool{}
	for _, row := range rows {
		mentions, _ := row["mentions"].([]any)
		if len(mentions) == 0 || slices.Contains(done, recordText(row, "event_id")) {
			continue
		}
		self := account()
		if self != "" && recordText(row, "author_id") != self && slices.Contains(mentions, any(self)) {
			threads[recordText(row, "thread_id")] = true
		}
	}
	return threads, nil
}
