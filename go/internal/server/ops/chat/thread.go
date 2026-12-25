package chat

import (
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/wire"
)

func (s Store) threadPaths(service, person, channel, thread string) (string, string, error) {
	channel, err := segment(channel)
	if err != nil {
		return "", "", err
	}
	thread, err = segment(thread)
	if err != nil {
		return "", "", err
	}
	root, err := s.root(service, person, false)
	if err != nil {
		return "", "", err
	}
	cache, err := s.root(service, person, true)
	if err != nil {
		return "", "", err
	}
	relative := filepath.Join("threads", channel, thread+".json")
	return filepath.Join(root, relative), filepath.Join(cache, relative), nil
}

func (s Store) thread(service, person, channel, thread string) (map[string]any, []map[string]any, error) {
	path, cache, err := s.threadPaths(service, person, channel, thread)
	if err != nil {
		return nil, nil, err
	}
	state, err := s.readRecord(path)
	if err != nil {
		return nil, nil, err
	}
	messages, err := s.readRecord(cache)
	if err != nil {
		return nil, nil, err
	}
	rows, _ := messages["messages"].([]any)
	result := make([]map[string]any, 0, len(rows))
	for _, raw := range rows {
		if row, ok := raw.(map[string]any); ok {
			result = append(result, row)
		}
	}
	return state, result, nil
}

func (s Store) saveThread(service, person, channel, thread string, messages []map[string]any, update func(map[string]any)) error {
	path, cache, err := s.threadPaths(service, person, channel, thread)
	if err != nil {
		return err
	}
	return s.Writes.Transaction(func(w *base.Writer) error {
		state, previous, err := s.thread(service, person, channel, thread)
		if err != nil {
			return err
		}
		if len(messages) > 0 {
			index := map[string]map[string]any{}
			for _, batch := range [][]map[string]any{previous, messages} {
				for _, row := range batch {
					id := recordText(row, "message_id")
					if id != "" {
						message := map[string]any{}
						for _, key := range []string{"channel_id", "thread_id", "message_id", "occurred_at", "author_id", "text", "mentions", "is_bot_message"} {
							message[key] = row[key]
						}
						index[id] = message
					}
				}
			}
			rows := slices.Collect(maps.Values(index))
			slices.SortFunc(rows, func(a, b map[string]any) int { return strings.Compare(position(a), position(b)) })
			if err := writeRecord(w, cache, map[string]any{"messages": rows[max(0, len(rows)-queueLimit):]}); err != nil {
				return err
			}
		}
		if update != nil {
			update(state)
		} else if len(state) > 0 {
			return nil
		}
		state["channel_id"], state["thread_id"] = channel, thread
		return writeRecord(w, path, state)
	})
}

// AdoptEffort promotes the bound thread from a recorded member judgment.
func (s Store) AdoptEffort(subject *wire.CommandRequestJsonInvocationWorkChat, person string, payload map[string]any) error {
	if subject == nil || payload["adopt_response_effort"] != true {
		return nil
	}
	selection, _ := payload["selection"].(map[string]any)
	effort := recordText(selection, "response_effort")
	if recordText(selection, "route") != "agent" || (effort != "default" && effort != "high") {
		return nil
	}
	if recordText(payload, "person_id") != person {
		return errors.New("judgment person differs from command")
	}
	return s.saveThread(subject.Service, person, subject.ChannelID, subject.ThreadID, nil, func(state map[string]any) {
		if state["effort"] != "high" {
			state["effort"] = effort
		}
	})
}
