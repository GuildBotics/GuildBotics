package commands

import (
	"crypto/sha256"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/host"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/server/ops/chat"
	"guildbotics/go/internal/wire"
)

const TranscriptFile = "transcripts.yml"

// FullTranscript reports whether the workspace opted into verbose output.
func FullTranscript(settings map[string]any) bool {
	return strings.EqualFold(strings.TrimSpace(stringField(settings, "detail")), "full")
}

func (t *turns) ledger(call string, args jsontext.Value) (any, *host.CallError) {
	r := t.started
	if call == "record_completion_missing" {
		var req wire.RecordCompletionMissingArgumentsJson
		if wire.Read(args, &req) != nil {
			return nil, t.recordError("host_record_invalid")
		}
		r.RecordWorkflowEvent("workflow.completion_missing", map[string]any{"attempt": req.Attempt, "max_attempts": req.MaxAttempts, "error": req.Error})
		return nil, nil
	}
	run, err := observability.OpenRunStore(t.workspace).Read(r.record.RunID)
	if err != nil {
		return nil, t.recordError("host_run_record_unavailable")
	}
	if call == "evidence" {
		evidence := []any{}
		if run != nil {
			evidence = append(evidence, run.ProviderEvidence...)
		}
		return evidence, nil
	}
	if run == nil || run.Result == nil {
		return nil, t.recordError("host_completion_missing")
	}
	if call == "record_completed" {
		var req wire.RecordCompletedArgumentsJson
		if wire.Read(args, &req) != nil {
			return nil, t.recordError("host_record_invalid")
		}
		r.RecordWorkflowEvent("workflow.completed", map[string]any{"attempt": req.Attempt, "status": run.Result.Status, "recovered": false})
	}
	return nil, nil
}

// RecordWorkflowEvent records a workflow fact in its trace and activity history.
func (s *Started) RecordWorkflowEvent(kind string, payload map[string]any) {
	payload["run_id"] = s.record.RunID
	safe, _ := s.mask.Local(payload).(map[string]any)
	s.trace.Event(kind, safe)
	settings := s.setting
	err := base.NewSharedWrites(settings.IdentityRoot, settings.Workspace).Transaction(func(w *base.Writer) error {
		record := s.trace.Correlation()
		record["type"], record["payload"] = kind, safe
		record["timestamp"] = base.FormatRFC3339(settings.now().UTC())
		_, err := observability.OpenActivityEvents(settings.Workspace).Record(w, record, s.mask)
		return err
	})
	if err != nil {
		settings.Log.Warn("cannot record workflow activity", "error", err)
	}
}

func (t *turns) requiredIO(args jsontext.Value) (any, *host.CallError) {
	var req struct {
		ID      string         `json:"record_id"`
		Payload map[string]any `json:"payload"`
	}
	if json.Unmarshal(args, &req, json.RejectUnknownMembers(true)) != nil || req.Payload == nil ||
		req.ID == "" || len(req.ID) > 64 || strings.Trim(req.ID, "0123456789abcdef") != "" {
		return nil, t.recordError("host_io_invalid")
	}
	s := t.started
	t.requiredOnce.Do(func() { t.requiredMask, t.requiredErr = s.recordingMasks(true) })
	if t.requiredErr != nil {
		return nil, t.recordError("host_io_redaction_unavailable")
	}
	do := func() error {
		value := maskKeys(t.requiredMask, map[string]any{
			"source": s.record.Source, "trace_id": s.record.RunID, "person_id": s.record.MemberID, "timestamp": base.FormatRFC3339(s.setting.now().UTC()), "payload": req.Payload,
		})
		data, err := base.CompactJSON(value)
		if err != nil {
			return err
		}
		dir := filepath.Join(t.workspace, ".guildbotics", "local", "run", "required-io")
		area := base.WorkspaceArea(t.workspace)
		if err := area.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		path := filepath.Join(dir, req.ID+".json")
		f, err := area.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		_, err = f.WriteString(data + "\n")
		if err == nil {
			err = f.Sync()
		}
		err = errors.Join(err, f.Close())
		if err != nil {
			_ = area.Remove(path)
		}
		if err != nil {
			return err
		}
		if inv := s.command.Invocation; inv != nil && inv.Work != nil && inv.Work.Chat != nil {
			payload := objectField(value.(map[string]any), "payload")
			store := chat.Store{Writes: base.NewSharedWrites(s.setting.IdentityRoot, t.workspace)}
			return store.AdoptEffort(inv.Work.Chat, s.command.PersonID, payload)
		}
		return nil
	}
	if err := do(); err != nil {
		return nil, t.storeError(err, "host_io_store_unavailable")
	}
	return nil, nil
}

func maskKeys(mask observability.Redactor, value any) any {
	switch item := value.(type) {
	case map[string]any:
		result := make(map[string]any, len(item))
		for key, value := range item {
			result[mask.Local(key).(string)] = maskKeys(mask, value)
		}
		return result
	case []any:
		result := make([]any, len(item))
		for i, value := range item {
			result[i] = maskKeys(mask, value)
		}
		return result
	default:
		return mask.Local(item)
	}
}

func (t *turns) recordError(key string) *host.CallError {
	return host.Refused(base.T(t.lang, "app_api.errors."+key))
}

// storeError is recordError, telling instead what to change where a link kept
// the host from the record.
func (t *turns) storeError(err error, key string) *host.CallError {
	if base.IsManagedLink(err) {
		return host.Refused(environment.Spoken(err, t.lang))
	}
	return t.recordError(key)
}

func (t *turns) record(args jsontext.Value) (any, *host.CallError) {
	var batch struct {
		Entries []map[string]any `json:"entries"`
	}
	if json.Unmarshal(args, &batch, json.RejectUnknownMembers(true)) != nil || batch.Entries == nil {
		return nil, t.recordError("host_record_invalid")
	}
	for _, entry := range batch.Entries {
		switch stringField(entry, "type") {
		case "event":
			key := objectField(entry, "conversation")
			if !t.validConversation(key) {
				return nil, t.recordError("host_conversation_scope")
			}
			if stringField(objectField(entry, "event"), "kind") == "" {
				return nil, t.recordError("host_record_invalid")
			}
		case "credential":
			if !t.tools[stringField(entry, "tool")] {
				return nil, t.recordError("host_conversation_scope")
			}
			if _, ok := entry["failed"].(bool); !ok {
				return nil, t.recordError("host_record_invalid")
			}
		case "summary":
			if !t.summaryTools[stringField(entry, "tool")] {
				return nil, t.recordError("host_conversation_scope")
			}
			if status := stringField(entry, "status"); status != "finished" && status != "failed" {
				return nil, t.recordError("host_record_invalid")
			}
		case "io":
			switch stringField(entry, "io_type") {
			case "cli_agent.request", "cli_agent.response", "llm.request", "llm.response", "jev.request", "jev.response":
				if objectField(entry, "payload") == nil {
					return nil, t.recordError("host_record_invalid")
				}
			default:
				return nil, t.recordError("host_record_invalid")
			}
		default:
			return nil, t.recordError("host_record_invalid")
		}
	}
	if _, failure := t.credentialOutcomes(args); failure != nil {
		return nil, failure
	}
	t.recordMu.Lock()
	defer t.recordMu.Unlock()
	for _, entry := range batch.Entries {
		if t.started.fullTranscript && entry["type"] == "event" {
			t.maskFragment(entry)
		}
		t.transcript(entry)
	}
	return nil, nil
}

// Match the streams joined by observability.collapse. A delta can span
// multiple record calls and unrelated events in the same command.
type streamKey struct{ span, name string }

func (t *turns) maskFragment(entry map[string]any) {
	event := objectField(entry, "event")
	if event["kind"] != "assistant" {
		return
	}
	key := streamKey{stringField(objectField(entry, "span"), "span_id"), stringField(event, "name")}
	switch key.name {
	case "completed":
		t.flushFragment(streamKey{key.span, "delta"})
		t.flushFragment(streamKey{key.span, "thinking"})
		return
	case "delta", "thinking":
	default:
		return
	}
	message := stringField(event, "message")
	if prev := t.fragments[key]; prev != nil {
		message = stringField(objectField(prev, "event"), "message") + message
		delete(t.fragments, key)
	}
	cut := t.started.mask.StreamCut(message)
	event["message"] = message
	if cut == len(message) {
		return
	}
	// Keep an inline credential with its label so redactEvent still sees both.
	for _, match := range inlineSecret.FindAllStringIndex(message, -1) {
		if match[0] < cut && cut < match[1] {
			cut = match[0]
			break
		}
	}
	if t.fragments == nil {
		t.fragments = make(map[streamKey]map[string]any)
	}
	pending := maps.Clone(entry)
	tail := maps.Clone(event)
	tail["message"] = strings.Clone(message[cut:])
	pending["event"] = tail
	t.fragments[key] = pending
	event["message"] = message[:cut]
}

func (t *turns) flushFragment(key streamKey) {
	if entry := t.fragments[key]; entry != nil {
		delete(t.fragments, key)
		t.transcript(entry)
	}
}

// Window.Close waits for all record calls, including on interrupted runs.
func (t *turns) flushFragments() {
	for key := range t.fragments {
		t.flushFragment(key)
	}
}

func (t *turns) transcript(entry map[string]any) {
	s := t.started
	record := s.trace.EventFields()
	span := objectField(entry, "span")
	record["kind"], record["workflow"], record["person_id"], record["command"] = "event", "", s.record.MemberID, s.command.Name
	record["timestamp"] = base.FormatRFC3339(s.setting.now().UTC())
	record["span_id"], record["parent_id"], record["call_id"], record["span"] = span["span_id"], span["parent_id"], span["call_id"], stringField(span, "name")
	attributes := objectField(record, "attributes")
	if attributes == nil {
		attributes = map[string]any{}
		record["attributes"] = attributes
	}
	var eventType, source string
	var payload map[string]any
	switch stringField(entry, "type") {
	case "io":
		record["kind"] = "io"
		eventType, source, payload = stringField(entry, "io_type"), "intelligence", objectField(entry, "payload")
		if !s.fullTranscript && eventType == "cli_agent.response" {
			text := s.mask.Local(stringField(payload, "stderr")).(string)
			start := max(0, len(text)-8192)
			for start < len(text) && !utf8.RuneStart(text[start]) {
				start++
			}
			payload["stderr"], payload["stderr_truncated"] = text[start:], start > 0
		}
	case "credential":
		tool := stringField(entry, "tool")
		eventType, source = "credential.verified", "cli_agent"
		attributes["credential.provider"], attributes["credential.cli_agent"] = "cli_agent", tool
		payload = map[string]any{"provider": "cli_agent", "cli_agent": tool, "person_id": s.record.MemberID}
		if entry["failed"] == true {
			eventType, payload["code"], attributes["error.category"] = "credential.failed", "authentication", "authentication"
		}
	case "summary":
		tool := stringField(entry, "tool")
		kind := "cli_agent"
		switch tool {
		case "openai", "anthropic", "gemini":
			kind = "llm"
			attributes["llm.provider"] = tool
		case "jev":
			kind = "jev"
		}
		attributes["agent.kind"], attributes["agent.slot"], attributes["agent.adapter"] = kind, entry["slot"], tool
		if kind == "cli_agent" {
			s.usage.Add(objectField(entry, "usage"))
		} else {
			attributes["credential.provider"] = kind
			if entry["status"] == "failed" {
				attributes["error.category"], attributes["error.status_code"] = entry["error_category"], entry["error_status_code"]
				if text := stringField(entry, "error_response"); text != "" && s.maskComplete {
					attributes["error.response"] = s.mask.Text(text)
				}
			}
		}
		eventType, source = "span."+stringField(entry, "status"), "intelligence"
		payload = map[string]any{"model": entry["model"], "model_specified": entry["model_specified"], "effort": entry["effort"], "usage": entry["usage"]}
		if payload["usage"] == nil {
			payload["usage"] = map[string]any{}
		}
		if entry["duration_ms"] != nil {
			payload["duration_ms"] = entry["duration_ms"]
		}
	case "event":
		key, event := objectField(entry, "conversation"), objectField(entry, "event")
		kind := stringField(event, "kind")
		label := strings.ToLower(kind + " " + stringField(event, "name"))
		if !s.fullTranscript && (strings.Contains(label, "delta") || strings.Contains(label, "thinking") || strings.Contains(label, "reasoning")) {
			return
		}
		attributes["agent.adapter"], attributes["agent.run_id"], attributes["agent.conversation_id"] = key["adapter"], s.record.RunID, digestConversation(key)
		attributes["agent.conversation_generation"], attributes["agent.context_cursor"] = entry["generation"], entry["context_cursor"]
		attributes["agent.provider_session_id"], attributes["agent.provider_turn_id"] = event["provider_session_id"], event["provider_turn_id"]
		for _, key := range []string{"kind", "provider_session_id", "provider_turn_id", "item_id"} {
			delete(event, key)
		}
		eventType, source, payload = "agent_runtime."+kind, "agent_runtime", redactEvent(s.mask.Local(event)).(map[string]any)
	case "decision_evaluated":
		attributes["agent.run_id"] = s.record.RunID
		raw := objectField(entry, "payload")
		payload = map[string]any{}
		for _, key := range []string{"evaluation_id", "brain", "model", "route", "reason", "response_effort", "error", "duration_ms"} {
			payload[key] = raw[key]
		}
		eventType, source, payload = "decision.evaluated", "decision", redactEvent(s.mask.Local(payload)).(map[string]any)
	default:
		return
	}
	record["type"], record["source"], record["payload"] = eventType, source, payload
	s.setting.Recorder.Diagnostics(t.workspace).Record(s.mask.Local(record).(map[string]any))
}

var inlineSecret = regexp.MustCompile(`(?i)((?:--)?(?:access[-_]?token|api[-_]?key|token|password|secret|authorization))(\s*(?:=|:)\s*|\s+)(?:bearer\s+)?[^\s,;]+`)

func redactEvent(value any) any {
	switch value := value.(type) {
	case string:
		value = inlineSecret.ReplaceAllString(value, "${1}${2}***")
		runes := []rune(value)
		return string(runes[:min(len(runes), 8192)])
	case map[string]any:
		for key, item := range value {
			lower := strings.ToLower(key)
			item = redactEvent(item)
			for _, word := range []string{"token", "secret", "password", "credential", "authorization"} {
				if strings.Contains(lower, word) {
					item = "***"
					break
				}
			}
			value[key] = item
		}
	case []any:
		value = value[:min(len(value), 100)]
		for i, item := range value {
			value[i] = redactEvent(item)
		}
	}
	return value
}

func stringField(value map[string]any, key string) string { s, _ := value[key].(string); return s }
func objectField(value map[string]any, key string) map[string]any {
	m, _ := value[key].(map[string]any)
	return m
}

func digestConversation(key map[string]any) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join([]string{
		stringField(key, "person_id"), stringField(key, "adapter"), stringField(key, "work_kind"), stringField(key, "work_identity"),
	}, "\x00"))))
}
