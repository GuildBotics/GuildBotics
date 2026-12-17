package execution

import (
	"context"
	"time"

	"guildbotics/go/internal/integrations"
	"guildbotics/go/internal/observability"
)

type ownerRun struct {
	key    WorkKey
	person string
	cancel context.CancelCauseFunc
}

// ControlRun serializes the journal write with admission, settlement and chat
// instructions. Only a persisted pause may cancel the matching turn.
func (q *Instructions) ControlRun(root, id, action string, now time.Time, save func(any) error) (bool, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if err := q.load(root); err != nil {
		return false, err
	}
	run, active := q.running[id]
	var i Instruction
	if action == "stop" {
		if !active || run.key[1] != root || run.cancel == nil {
			return false, nil
		}
		k := run.key
		i = Instruction{SourceRun: id, Owner: run.person, Kind: k[3], URL: k[4], Action: "pause"}
		if k[0] == "chat" {
			i.Kind, i.URL, i.Channel, i.Thread = "chat", k[2], k[3], k[4]
		}
	} else {
		for _, c := range q.control {
			if c.Service == "desktop" && c.SourceRun == id && c.Action == "pause" {
				i = c.Instruction
				i.Action = "resume"
				break
			}
		}
		if i.SourceRun == "" || active {
			return false, nil
		}
	}
	i.Author, i.Service, i.Event = "owner", "desktop", id+"-"+action
	i.Position = integrations.MessagePosition(now, i.Event)
	if old := q.control[i.Work(root)]; old.Position >= i.Position {
		i.Position = old.Position + " " + i.Event
	}
	if err := save([]Instruction{i}); err != nil {
		return false, err
	}
	q.add([]Instruction{i})
	if active {
		run.cancel(ErrPaused)
		run.cancel = nil
		q.running[id] = run
	}
	return true, nil
}

func (q *Instructions) PausedWorks(root string) ([]Active, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if err := q.load(root); err != nil {
		return nil, err
	}
	rows := []Active{}
	store := observability.OpenRunStore(root)
	for _, c := range q.control {
		if c.Service != "desktop" || c.Action != "pause" {
			continue
		}
		record, err := store.Read(c.SourceRun)
		if err != nil {
			return nil, err
		}
		if record == nil {
			continue
		}
		rows = append(rows, Active{
			ID: c.SourceRun, Person: c.Owner, Source: record.Source, Started: record.StartedAt,
			Command: record.WorkIdentity["command"], Target: target(*record, observability.NewRedactor(nil)), Paused: true,
		})
	}
	return rows, nil
}
