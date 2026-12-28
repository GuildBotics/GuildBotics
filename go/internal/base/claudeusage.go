package base

import "time"

// ClaudeUsage is a single reading from the CLI on one machine.
type ClaudeUsage struct {
	CheckedAt time.Time      `json:"checked_at"`
	Windows   []ClaudeWindow `json:"windows"`
}

type ClaudeWindow struct {
	Window      string    `json:"window"`
	UsedPercent float64   `json:"used_percent"`
	ResetsAt    time.Time `json:"resets_at,omitzero"`
}

// Valid keeps free-form CLI output out of both inventory and the API.
func (u *ClaudeUsage) Valid() bool {
	if u == nil || u.CheckedAt.IsZero() || len(u.Windows) == 0 {
		return false
	}
	seen := map[string]bool{}
	for _, w := range u.Windows {
		switch w.Window {
		case "session", "week", "Sonnet", "Opus", "Haiku", "Fable":
		default:
			return false
		}
		if seen[w.Window] || w.UsedPercent < 0 || w.UsedPercent > 100 || (!w.ResetsAt.IsZero() && !w.ResetsAt.After(u.CheckedAt)) {
			return false
		}
		seen[w.Window] = true
	}
	return true
}
