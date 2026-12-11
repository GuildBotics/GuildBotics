package chat

import (
	"strings"
	"time"
)

type subscription struct {
	ID, Name, Participation    string
	Startup, Interval, Overlap time.Duration
	Limit                      int
}

func subscriptions(member map[string]any) []subscription {
	rows, _ := member["message_channels"].([]any)
	var result []subscription
	for _, row := range rows {
		channel, _ := row.(map[string]any)
		info, _ := channel["channel_info"].(map[string]any)
		settings, _ := channel["chat"].(map[string]any)
		if len(settings) == 0 {
			settings, _ = info["chat"].(map[string]any)
		}
		if settings == nil || settings["enabled"] == false {
			continue
		}
		text := func(m map[string]any, key string) string {
			value, _ := m[key].(string)
			return strings.TrimSpace(value)
		}
		number := func(key string, fallback float64) float64 {
			switch value := settings[key].(type) {
			case float64:
				return max(0, value)
			case int64:
				return float64(max(0, value))
			case int:
				return float64(max(0, value))
			default:
				return fallback
			}
		}
		id, name := text(settings, "channel_id"), text(settings, "channel_name")
		if id == "" {
			id = text(info, "channel_id")
		}
		if name == "" {
			name = text(channel, "name")
		}
		participation := strings.ToLower(text(settings, "participation"))
		if participation != "social" && participation != "muted" {
			participation = "strict"
		}
		result = append(result, subscription{
			ID: id, Name: name, Participation: participation,
			Startup:  time.Duration(number("startup_backfill_minutes", 60)) * time.Minute,
			Interval: time.Duration(number("backfill_interval_seconds", 300) * float64(time.Second)),
			Overlap:  time.Duration(number("backfill_overlap_seconds", 60) * float64(time.Second)),
			Limit:    max(1, int(number("backfill_limit", 100))),
		})
	}
	return result
}

func HasSubscriptions(member map[string]any) bool {
	for _, sub := range subscriptions(member) {
		if sub.ID != "" || sub.Name != "" {
			return true
		}
	}
	return false
}
