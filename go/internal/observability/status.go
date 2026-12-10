package observability

// Status of a whole execution, in precedence order, shared by all readers.

import (
	"slices"
	"strings"
)

// TraceCompletedEventTypes are the events that end a whole execution.
var TraceCompletedEventTypes = []string{
	"command.finished",
	"member.command.finished",
	"system.finished",
	"diagnostics.completed",
	"verify.completed",
	"review_limit.finished",
}

// TraceStatus folds a trace's records into its status.
type TraceStatus struct {
	observed    string
	completion  string
	dispatch    string
	rateLimited bool
	deferred    bool
}

// Observe takes the lifecycle state a record of the run names.
func (s *TraceStatus) Observe(lifecycle string) {
	switch lifecycle {
	case "running":
		s.observed = "running"
	case "succeeded", "success":
		s.observed = "success"
	case "failed", "cancelled", "interrupted":
		s.observed = "failed"
	default:
		s.observed = "info"
	}
}

// Add folds one record.
func (s *TraceStatus) Add(record any) {
	text := func(key string) string { return asText(get(record, key)) }
	switch text("kind") {
	case "log":
		if level := strings.ToUpper(text("level")); level == "ERROR" || level == "CRITICAL" {
			s.observed = "failed"
		}
		return
	case "event":
	default:
		return
	}
	switch event := text("type"); {
	case event == "command.deferred" || event == "review_limit.deferred":
		s.deferred = true
	case event == "workflow.rate_limited":
		s.rateLimited = true
	case event == "chat_dispatch.abandoned":
		s.dispatch = "abandoned"
	case event == "chat_dispatch.retry_scheduled":
		s.dispatch = "retry_scheduled"
	case event == "workflow.completed" || event == "workflow.completion_missing":
		switch {
		case eqStr(get(record, "payload", "status"), "awaiting_checks"):
			s.completion = "awaiting_checks"
		case event == "workflow.completed":
			s.completion = "success"
		default:
			s.completion = "incomplete"
		}
	case strings.HasSuffix(event, ".failed"):
		s.observed = "failed"
	case s.observed == "failed" || s.observed == "success":
	case slices.Contains(TraceCompletedEventTypes, event):
		s.observed = "success"
	case strings.HasSuffix(event, ".started") || strings.HasSuffix(event, ".finished"):
		s.observed = "running"
	}
}

// Resolve is the status the folded records give the execution.
func (s *TraceStatus) Resolve() string {
	switch {
	case s.dispatch == "abandoned":
		return "abandoned"
	case s.rateLimited:
		return "rate_limited"
	case s.dispatch != "":
		return s.dispatch
	case s.completion != "":
		return s.completion
	case s.deferred || s.observed == "":
		return "info"
	}
	return s.observed
}
