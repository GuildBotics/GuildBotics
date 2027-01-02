package api

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
)

type recordPresentation struct {
	LabelKey   string         `json:"label_key"`
	Label      string         `json:"label_fallback"`
	MessageKey string         `json:"message_key"`
	Message    string         `json:"message"`
	Params     map[string]any `json:"message_params"`
	Tone       string         `json:"tone"`
	Effort     string         `json:"effort"`
}

const diagnosticLabels = "diagnostics.executions.eventTypes."
const diagnosticMessages = "diagnostics.executions.messages."

func recordText(object map[string]any, keys ...string) string {
	for _, key := range keys {
		if s := jsonTextField(object, key); s != "" {
			return s
		}
	}
	return ""
}

func (a *API) presentTrace(value any) any {
	local := a.now().Location()
	if a.memberLocalTime != nil {
		if zone := a.memberLocalTime(); zone != nil {
			local = zone
		}
	}
	for _, raw := range diagnosticArray(jsonObject(value)["records"]) {
		if record := jsonObject(raw); record != nil {
			record["presentation"] = presentRecord(record, local)
		}
	}
	return value
}

func presentRecord(raw map[string]any, local *time.Location) recordPresentation {
	event := jsonTextField(raw, "type")
	payload := jsonObject(raw["payload"])
	attrs := jsonObject(raw["attributes"])
	p := recordPresentation{Label: event, Tone: "neutral", Params: map[string]any{}}
	switch jsonTextField(raw, "kind") {
	case "log":
		p.Label = strings.ToUpper(firstDiagnosticText(jsonTextField(raw, "level"), "LOG"))
		p.Message = jsonTextField(raw, "message")
		switch p.Label {
		case "ERROR", "CRITICAL":
			p.Tone = "danger"
		case "WARNING":
			p.Tone = "warning"
		}
	case "io":
		switch event {
		case "llm.request", "llm.response", "cli_agent.request", "cli_agent.response", "command.output":
			p.LabelKey = "diagnostics.executions.ioTypes." + strings.ReplaceAll(event, ".", "_")
		}
		p.Label = firstDiagnosticText(event, "I/O")
		p.Message = firstDiagnosticText(jsonTextField(raw, "message"), recordText(payload, "message", "prompt", "stdout", "output"), event)
		p.Tone, p.Effort = "info", jsonTextField(jsonObject(payload["effort"]), "resolved")
	case "memory":
		action := firstDiagnosticText(jsonTextField(attrs, "memory.action"), strings.TrimPrefix(event, "memory."))
		if action != "" {
			p.LabelKey = "diagnostics.memory.actions." + action
		}
		p.Label, p.Message = firstDiagnosticText(action, "memory"), firstDiagnosticText(jsonTextField(raw, "message"), event)
		switch action {
		case "record":
			p.Tone = "success"
		case "recall", "get", "update", "promote":
			p.Tone = "info"
		case "archive":
			p.Tone = "warning"
		}
	default:
		p.event(raw, payload, attrs, event, local)
		p.Message = firstDiagnosticText(p.Message, event)
	}
	return p
}

func firstDiagnosticText(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func diagnosticValue(m map[string]any, key string, fallback any) any {
	if value, ok := m[key]; ok {
		return value
	}
	return fallback
}

func (p *recordPresentation) event(raw, data, attrs map[string]any, event string, local *time.Location) {
	prefix, suffix, _ := strings.Cut(event, ".")
	switch {
	case prefix == "command" || strings.HasPrefix(event, "member.command."):
		phase := event[strings.LastIndex(event, ".")+1:]
		p.LabelKey, p.Label = diagnosticLabels+"command_"+phase, "command."+phase
		var reason string
		p.Tone = "success"
		switch phase {
		case "failed", "deferred":
			reason = recordText(data, "message", "error", "error_type", "code")
			p.Tone = "danger"
			if phase == "deferred" {
				p.Tone = "info"
			}
		case "artifacts_unsaved":
			reason, p.Tone = jsonTextField(data, "message"), "warning"
		}
		p.Message = firstDiagnosticText(reason, jsonTextField(raw, "command"), jsonTextField(data, "command"), p.Label)
	case event == "scheduler.worker.failed":
		p.LabelKey, p.MessageKey, p.Tone = diagnosticLabels+"scheduler_worker_failed", diagnosticMessages+"scheduler_worker_failed", "danger"
		p.Params = map[string]any{"source": diagnosticValue(data, "source", ""), "count": diagnosticValue(data, "consecutive_errors", 0), "limit": diagnosticValue(data, "consecutive_error_limit", 0)}
	case prefix == "scheduler" || prefix == "events":
		p.LabelKey = diagnosticLabels + "scheduler"
		if prefix == "events" {
			p.LabelKey = diagnosticLabels + "event_listener"
		}
		p.Message = recordText(data, "error", "message")
		if p.Message == "" {
			p.MessageKey = diagnosticMessages + prefix + "_" + suffix
		}
		switch suffix {
		case "failed":
			p.Tone = "danger"
		case "stopping":
			p.Tone = "warning"
		case "starting", "running":
			p.Tone = "success"
		}
	case prefix == "agent_runtime":
		p.agentEvent(data, event, suffix)
	case event == "gateway.route_refused":
		p.LabelKey, p.Tone = diagnosticLabels+"gateway_route_refused", "info"
		p.Message = strings.TrimSpace(jsonTextField(data, "method") + " " + jsonTextField(data, "path"))
	case event == "registered.operation":
		p.LabelKey, p.Tone = diagnosticLabels+"registered_operation", "info"
		if jsonTextField(data, "outcome") != "done" {
			p.Tone = "warning"
		}
		p.Message = strings.TrimSpace(strings.Join([]string{jsonTextField(data, "repository"), jsonTextField(data, "operation"),
			jsonTextField(data, "state"), jsonTextField(data, "outcome")}, " "))
	case event == "agent_environment.network_egress_candidate":
		p.LabelKey, p.Tone = diagnosticLabels+"network_egress_candidate", "info"
		var destinations []string
		for _, candidate := range diagnosticArray(data["candidates"]) {
			row := jsonObject(candidate)
			if destination := jsonTextField(row, "destination"); destination != "" {
				switch port := row["port"].(type) {
				case uint64:
					if port > 0 {
						destination = fmt.Sprintf("%s:%d", destination, port)
					}
				case int64:
					if port > 0 {
						destination = fmt.Sprintf("%s:%d", destination, port)
					}
				}
				destinations = append(destinations, destination)
			}
		}
		p.Message = firstDiagnosticText(strings.Join(destinations, ", "), jsonTextField(data, "message"))
	case prefix == "span":
		p.LabelKey, p.Tone = "diagnostics.executions.spanEvents."+suffix, "success"
		parts := []string{jsonTextField(data, "model"), jsonTextField(data, "effort")}
		var ms float64
		switch n := data["duration_ms"].(type) {
		case float64:
			ms = n
		case int64:
			ms = float64(n)
		case uint64:
			ms = float64(n)
		default:
			ms = math.NaN()
		}
		if !math.IsNaN(ms) {
			if ms < 1000 {
				parts = append(parts, fmt.Sprintf("%.0fms", max(0, math.RoundToEven(ms))))
			} else {
				parts = append(parts, fmt.Sprintf("%.1fs", ms/1000))
			}
		}
		p.Message = diagnosticParts(parts)
		if suffix == "failed" {
			p.Tone = "danger"
		}
	case prefix == "workflow" || prefix == "chat_dispatch":
		p.workflowEvent(raw, data, event, local)
	default:
		p.eventDetails(raw, data, attrs, event)
	}
}

func diagnosticParts(parts []string) string {
	return strings.Join(slices.DeleteFunc(parts, func(s string) bool { return s == "" }), " · ")
}

func (p *recordPresentation) agentEvent(data map[string]any, event, subtype string) {
	name := ""
	switch subtype {
	case "process", "turn", "assistant", "command", "file_change", "tool", "approval", "usage", "failed":
		name = subtype
	}
	spoken := jsonTextField(data, "name")
	if subtype == "assistant" {
		if data["partial"] == true {
			name = "assistant_partial"
		}
		if spoken == "thinking" {
			name = "assistant_thinking"
		}
	}
	if subtype == "approval" && spoken == "policy" {
		name = "approval_policy"
	}
	if name != "" {
		p.LabelKey = "diagnostics.executions.agentRuntime." + name
	}
	p.Message = jsonTextField(data, "message")
	if p.Message == "" && spoken != "" {
		p.MessageKey = "diagnostics.executions.eventNames." + spoken
	}
	p.Message = firstDiagnosticText(p.Message, spoken, event)
	if subtype == "failed" {
		p.Tone = "danger"
	}
}

func (p *recordPresentation) eventDetails(raw, data, attrs map[string]any, event string) {
	label := strings.ReplaceAll(event, ".", "_")
	p.LabelKey = diagnosticLabels + label
	switch event {
	case "decision.evaluated":
		var parts []string
		for _, key := range []string{"brain", "model", "route", "reason", "error"} {
			if value := data[key]; value != nil && value != "" && value != false {
				display, ok := value.(string)
				if !ok {
					display = diagnosticJSON(value)
				}
				parts = append(parts, display)
			}
		}
		p.Message, p.Tone = diagnosticParts(parts), "info"
		if jsonTextField(data, "error") != "" {
			p.Tone = "warning"
		}
	case "repository.push", "pull_request.item", "ticket.item", "ticket.comment", "target.recorded":
		pull, ticket := jsonObject(data["pull_request"]), jsonObject(data["ticket"])
		target := firstDiagnosticText(jsonTextField(attrs, "target.label"), jsonTextField(pull, "label"), jsonTextField(ticket, "label"))
		title := firstDiagnosticText(jsonTextField(pull, "title"), jsonTextField(ticket, "title"), jsonTextField(data, "title"), jsonTextField(attrs, "target.title"))
		p.Message, p.Tone = diagnosticParts([]string{target, title}), "success"
		if ref := jsonTextField(data, "ref"); event == "repository.push" && ref != "" {
			p.Message = strings.TrimPrefix(ref, "refs/heads/")
		}
		p.Message = firstDiagnosticText(p.Message, jsonTextField(data, "action"), event)
	case "credential.failed", "credential.verified":
		provider := firstDiagnosticText(jsonTextField(data, "provider"), "provider")
		if provider == "cli_agent" {
			provider = firstDiagnosticText(jsonTextField(data, "cli_agent"), provider)
		}
		p.MessageKey, p.Message, p.Tone = diagnosticMessages+label, provider, "success"
		p.Params["provider"] = provider
		if event == "credential.failed" {
			code := firstDiagnosticText(jsonTextField(data, "code"), "authentication")
			p.Message, p.Tone, p.Params["code"] = code, "danger", code
		}
	case "verify.completed", "diagnostics.completed":
		ok := data["ok"] == true
		p.MessageKey, p.Tone = diagnosticMessages+label, "danger"
		p.Params = map[string]any{"count": len(diagnosticArray(data["checks"])), "ok": ok}
		if ok {
			p.Tone = "success"
		}
	case "system.started", "system.finished":
		p.Message = firstDiagnosticText(recordText(attrs, "service_run_id", "system_session_id"), jsonTextField(data, "path"), event)
		if event == "system.started" {
			p.Tone = "success"
		}
	case "session.pointer":
		p.Message = firstDiagnosticText(jsonTextField(data, "path"), jsonTextField(attrs, "session.path"), event)
	case "workspace.changed":
		p.Message = firstDiagnosticText(jsonTextField(data, "workspace"), event)
	case "target.scope_refused":
		p.Message, p.Tone = firstDiagnosticText(jsonTextField(data, "target"), event), "danger"
	case "chat.receive_state_reset":
		p.MessageKey = diagnosticMessages + label
		p.Params = map[string]any{"members": diagnosticValue(data, "members", 0), "channels": diagnosticValue(data, "channels", 0)}
	default:
		p.LabelKey = diagnosticLabels + "unknown"
		p.Message = firstDiagnosticText(jsonTextField(raw, "message"), recordText(data, "message", "error", "code", "error_type"), event)
		switch {
		case strings.HasSuffix(event, ".failed"):
			p.Tone = "danger"
		case strings.Contains(event, "running") || strings.Contains(event, "started") || strings.Contains(event, "finished"):
			p.Tone = "success"
		case strings.Contains(event, "stopping"):
			p.Tone = "warning"
		}
	}
}

func (p *recordPresentation) workflowEvent(raw, data map[string]any, event string, local *time.Location) {
	label := strings.ReplaceAll(event, ".", "_")
	known := slices.Contains([]string{"workflow.completed", "workflow.completion_missing", "workflow.rate_limited", "chat_dispatch.retry_scheduled", "chat_dispatch.abandoned"}, event)
	if known {
		p.LabelKey = diagnosticLabels + label
	}
	problem := recordText(data, "error", "message")
	attempt, retryAt, suffix := "attempt_count", diagnosticValue(data, "next_attempt_at", ""), ""
	p.Message = firstDiagnosticText(problem, event)
	if strings.HasPrefix(event, "workflow.") {
		p.Message = firstDiagnosticText(problem, jsonTextField(raw, "command"), event)
		attempt, retryAt = "attempt", ""
		if stamp, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(jsonTextField(data, "retry_after_at"))); err == nil {
			retryAt, suffix = stamp.In(local).Format("2006-01-02 15:04:05-07:00"), "_with_reset"
		} else if hint := jsonTextField(data, "retry_after_text"); hint != "" {
			retryAt, suffix = hint, "_with_hint"
		}
	}
	p.Params = map[string]any{"run": diagnosticValue(data, "run_id", ""), "attempt": diagnosticValue(data, attempt, 0), "max_attempts": diagnosticValue(data, "max_attempts", 0), "retry_at": retryAt}
	p.Tone = "success"
	switch event {
	case "workflow.completion_missing", "chat_dispatch.abandoned":
		p.Tone = "danger"
	case "workflow.rate_limited", "chat_dispatch.retry_scheduled":
		p.Tone = "warning"
	}
	if known && problem == "" && p.Tone != "danger" {
		p.MessageKey = diagnosticMessages + label
		if event == "workflow.rate_limited" {
			p.MessageKey += suffix
		}
	}
}
