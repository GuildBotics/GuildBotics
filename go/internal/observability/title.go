package observability

// Title resolution. Callers supply the costly run lookup and localized trigger.

import (
	"strings"
)

// IsReadOnlyAction tells a record that only read its target.
func IsReadOnlyAction(attributes any) bool {
	switch asText(get(attributes, "memory.action")) {
	case "recall", "get", "touch":
		return true
	}
	return eqStr(get(attributes, "target.action"), "inspected")
}

// FirstSeenAttributes merges the records' attributes. Records must be in
// timestamp order; the earliest value of each key wins.
func FirstSeenAttributes(records []any) map[string]any {
	merged := map[string]any{}
	for _, record := range records {
		attrs, _ := asObject(get(record, "attributes"))
		for key, value := range attrs {
			if _, ok := merged[key]; !ok {
				merged[key] = clone(value)
			}
		}
	}
	return merged
}

// TargetReferenceLabel names a target by its kind and label.
func TargetReferenceLabel(kind, label string) string {
	if label == "" {
		return ""
	}
	if kind == "pull_request" {
		return "PR " + label
	}
	return "Ticket " + label
}

// ResolveTraceTitle picks a trace's title. The summary lookup is lazy, and
// the trigger formatter owns localization.
func ResolveTraceTitle(records []any, attributes map[string]any, command, workflow, fallback string,
	completionSummary func() string, chatTrigger func(provider string) string) string {
	attr := func(key string) string { return asText(attributes[key]) }
	if target := attr("target.title"); target != "" {
		return target
	}
	for _, line := range lines(completionSummary()) {
		if summary := strings.TrimSpace(line); summary != "" {
			return summary
		}
	}
	payloadTitle := ""
	for _, r := range records {
		if !IsReadOnlyAction(get(r, "attributes")) {
			if title := asText(get(r, "payload", "title")); title != "" {
				payloadTitle = title
				break
			}
		}
	}
	reference := TargetReferenceLabel(attr("target.kind"), attr("target.label"))
	if value := firstNonEmpty(attr("memory.title"), payloadTitle, reference); value != "" {
		return value
	}
	if provider := strings.TrimSpace(attr("chat.provider")); provider != "" && chatTrigger != nil {
		if label := chatTrigger(provider); label != "" {
			return label
		}
	}
	field := func(key string) string {
		for _, r := range records {
			for _, v := range []any{get(r, "payload", "fields", key), get(r, "payload", key)} {
				if s := asText(v); s != "" {
					return s
				}
			}
		}
		return ""
	}
	if value := firstNonEmpty(field("prompt"), workflow, command, attr("memory.doc_id"), field("brain"), field("cli_agent")); value != "" {
		return value
	}
	for _, r := range records {
		for _, key := range []string{"type", "event", "message"} {
			if s := asText(get(r, key)); s != "" {
				return s
			}
		}
	}
	return fallback
}
