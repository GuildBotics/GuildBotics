package chat

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"guildbotics/go/internal/base"
)

type Store struct {
	Writes *base.SharedWrites
}

func (s Store) area() base.Area { return base.WorkspaceArea(s.Writes.Workspace) }

func segment(value string) (string, error) {
	var result strings.Builder
	invalid := false
	for _, c := range value {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("._-", c) {
			result.WriteRune(c)
			invalid = false
		} else if !invalid {
			result.WriteByte('_')
			invalid = true
		}
	}
	switch value := result.String(); value {
	case "", ".", "..":
		return "", errors.New("invalid chat state segment")
	default:
		return value, nil
	}
}

func (s Store) root(service, person string, local bool) (string, error) {
	provider, err := segment(service)
	if err != nil {
		return "", err
	}
	member, err := segment(person)
	if err != nil {
		return "", err
	}
	kind := "state/chat_state"
	if local {
		kind = "local/chat-cache"
	}
	return filepath.Join(s.Writes.Workspace, ".guildbotics", kind, provider, member), nil
}

// ReadQueue returns the channel cursor and its pending inputs.
func (s Store) ReadQueue(service, person, channel string) (map[string]any, map[string]any, error) {
	cursorPath, queuePath, err := s.channelFiles(service, person, channel)
	if err != nil {
		return nil, nil, err
	}
	cursor, err := s.readRecord(cursorPath)
	if err != nil {
		return nil, nil, err
	}
	queue, err := s.readRecord(queuePath)
	return cursor, queue, err
}

func (s Store) readRecord(path string) (map[string]any, error) {
	data, present, err := s.area().ReadIfPresent(path)
	if err != nil {
		return nil, err
	}
	if !present {
		return map[string]any{}, nil
	}
	var record map[string]any
	if err := json.Unmarshal(data, &record); err != nil {
		return nil, fmt.Errorf("read chat record %s: %w", path, err)
	}
	if record == nil {
		return nil, fmt.Errorf("chat record %s must be an object", path)
	}
	return record, nil
}

func writeRecord(w *base.Writer, path string, record map[string]any) error {
	record["schema_version"] = base.SharedRecordSchemaVersion
	return w.WriteJSON(path, record)
}

func (s Store) entries(path string) ([]os.DirEntry, error) {
	items, err := s.area().ReadDir(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return items, err
}

// ResetReceive discards pending input and tracked threads, retaining processed cursors.
func (s Store) ResetReceive(service string, persons []string, cutoff string) (int, error) {
	if len(persons) == 0 {
		return 0, nil
	}
	count := 0
	err := s.Writes.Transaction(func(w *base.Writer) error {
		for _, person := range persons {
			root, err := s.root(service, person, false)
			if err != nil {
				return err
			}
			cache, err := s.root(service, person, true)
			if err != nil {
				return err
			}
			channels := map[string]bool{}
			for _, kind := range []string{"channels", "pending_events", "threads"} {
				items, err := s.entries(filepath.Join(root, kind))
				if err != nil {
					return err
				}
				for _, item := range items {
					if kind == "threads" && item.IsDir() {
						channels[item.Name()] = true
					}
					if kind != "threads" && item.Type().IsRegular() && filepath.Ext(item.Name()) == ".json" {
						channels[strings.TrimSuffix(item.Name(), ".json")] = true
					}
				}
			}
			if err := writeRecord(w, filepath.Join(root, "receive_cutoff.json"), map[string]any{"cutoff": cutoff}); err != nil {
				return err
			}
			for channel := range channels {
				if normalized, err := segment(channel); err != nil || normalized != channel {
					return fmt.Errorf("invalid recorded channel segment %q", channel)
				}
				if err := w.Delete(filepath.Join(root, "pending_events", channel+".json")); err != nil {
					return err
				}
				for _, parent := range []string{root, cache} {
					dir := filepath.Join(parent, "threads", channel)
					items, err := s.entries(dir)
					if err != nil {
						return err
					}
					for _, item := range items {
						if item.Type().IsRegular() && filepath.Ext(item.Name()) == ".json" {
							if err := w.Delete(filepath.Join(dir, item.Name())); err != nil {
								return err
							}
						}
					}
					// A directory may contain unrelated files. Only recorded JSON was removed.
					_ = w.Delete(dir)
				}
				count++
			}
		}
		return nil
	})
	return count, err
}
