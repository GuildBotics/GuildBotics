package member

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"guildbotics/go/internal/base"
)

// Format renders the member's JSON payload or its Markdown view.
func Format(value any, format, language string) (string, error) {
	raw, err := base.CompactJSON(value)
	if err != nil || format != "markdown" {
		return raw, err
	}
	normalized, err := base.ParseJSON([]byte(raw))
	if err != nil {
		return "", err
	}
	payload, ok := normalized.(map[string]any)
	if !ok {
		return raw, nil
	}
	render := func(key string) string { return base.T(language, "cli.member.output."+key) }
	var lines []string
	for _, key := range slices.Sorted(maps.Keys(payload)) {
		item := payload[key]
		switch key {
		case "communication_style":
			if style, ok := item.(map[string]any); ok {
				lines = append(lines, "## "+render(key))
				for _, field := range []string{"active_member_instruction", "voice_basis", "interactive_replies", "comments", "neutral_documents", "machine_outputs"} {
					if value, ok := style[field]; ok {
						text, _ := value.(string)
						lines = append(lines, fmt.Sprintf("- **%s**: %s", field, text))
					}
				}
				continue
			}
		case "capabilities":
			if text, ok := item.(string); ok {
				lines = append(lines, "## "+render(key), text)
				continue
			}
		case "failed_logs":
			if logs, ok := item.([]any); ok {
				lines = append(lines, "## "+render(key))
				if len(logs) == 0 {
					lines = append(lines, "_"+render("no_failed_logs")+"_")
				}
				for _, entry := range logs {
					if job, ok := entry.(map[string]any); ok {
						lines = append(lines, formatLog(job, render)...)
					}
				}
				continue
			}
		}
		text, ok := item.(string)
		if !ok {
			text, _ = base.CompactJSON(item)
		}
		lines = append(lines, fmt.Sprintf("- **%s**: %s", key, text))
	}
	return strings.Join(lines, "\n"), nil
}

func formatLog(job map[string]any, render func(string) string) []string {
	name, _ := job["name"].(string)
	if name == "" {
		name = render("unnamed_job")
	}
	conclusion, _ := job["conclusion"].(string)
	if conclusion == "" {
		conclusion = render("unknown")
	}
	log, _ := job["log"].(string)
	delete(job, "log")
	metadata, _ := base.CompactJSON(job)
	longest, span := 0, 0
	for _, r := range log {
		if r == '`' {
			span++
			longest = max(longest, span)
		} else {
			span = 0
		}
	}
	fence := strings.Repeat("`", max(3, longest+1))
	return []string{"### " + name + " (" + conclusion + ")", metadata, fence + "text", strings.TrimRight(log, "\n"), fence}
}
