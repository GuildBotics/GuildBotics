package execution

import (
	"maps"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/observability"
)

// CLIResult names the model requested by the run, not the model reported
// by the provider. A handled limit can belong to a successful workflow.
type CLIResult struct {
	Tool, Model string
	Limited     bool
}

type choice struct{ tool, model string }
type limit struct {
	last, until time.Time
	reset       string
	stops       []observability.CLILimit
}

type Limits map[choice]limit

// ActiveLimits is a snapshot shared by the ticket selector and member status.
func ActiveLimits(workspace string, now time.Time) (Limits, error) {
	limits, err := readLimits(observability.OpenRunStore(workspace), nil)
	maps.DeleteFunc(limits, func(_ choice, l limit) bool { return !now.Before(l.until) })
	return limits, err
}

func readLimits(store observability.RunStore, w *base.Writer) (Limits, error) {
	stops, err := store.PendingLimits(w)
	if err != nil {
		return nil, err
	}
	limits := Limits{}
	for _, stop := range stops {
		key := choice{stop.Tool, stop.Model}
		at, ok := base.ParseTimestamp(stop.At)
		if !ok {
			continue
		}
		l := limits[key]
		l.stops = append(l.stops, stop)
		if at.After(l.last) {
			l.last = at
		}
		reset := stop.RetryAt
		until, known := base.ParseTimestamp(reset)
		if !known {
			until, reset = at.Add(time.Hour), ""
		}
		if until.After(l.until) || until.Equal(l.until) && known {
			l.until, l.reset = until, reset
		}
		limits[key] = l
	}
	return limits, nil
}

// Ticket returns the reset to display (empty if unknown) and whether a
// new ticket must wait. The ticket handler selects its own effort level.
func (limits Limits) Ticket(roots config.CommandRoots, person, language string) (string, bool, error) {
	if len(limits) == 0 {
		return "", false, nil
	}
	tool, model, err := roots.CommandCLI(person, language, "functions/handle_ticket")
	l, limited := limits[choice{tool, model}]
	return l.reset, limited, err
}

// An observation has to postdate the last stop, even if an earlier stop
// has the longer reset. Clearing all of them keeps restarts from reviving it.
func clearLimits(store observability.RunStore, w *base.Writer, tool string, model *string, at time.Time) error {
	limits, err := readLimits(store, w)
	if err != nil {
		return err
	}
	for key, l := range limits {
		if key.tool != tool || model != nil && key.model != *model || !at.After(l.last) {
			continue
		}
		for _, stop := range l.stops {
			if err := store.ClearLimit(w, stop, at); err != nil {
				return err
			}
		}
	}
	return nil
}

// UsageAvailable clears all models only for an observation with no exhausted window.
func UsageAvailable(identity, root, tool string, at time.Time) error {
	return base.NewSharedWrites(identity, root).Transaction(func(w *base.Writer) error {
		return clearLimits(observability.OpenRunStore(root), w, tool, nil, at)
	})
}
