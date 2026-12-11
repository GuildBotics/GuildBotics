package commands

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"path/filepath"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/environment/host"
)

func (t *turns) validConversation(key map[string]any) bool {
	return stringField(key, "person_id") == t.command.PersonID &&
		stringField(key, "work_kind") == t.command.WorkKind &&
		stringField(key, "work_identity") == t.command.WorkIdentity &&
		t.tools[stringField(key, "adapter")]
}

func (t *turns) conversation(call string, args jsontext.Value) (any, *host.CallError) {
	var req map[string]any
	if json.Unmarshal(args, &req) != nil {
		return nil, t.recordError("host_record_invalid")
	}
	record := objectField(req, "record")
	key := objectField(record, "key")
	if call == "resolve" {
		key = objectField(req, "key")
	}
	if !t.validConversation(key) {
		return nil, t.recordError("host_conversation_scope")
	}
	dir := filepath.Join(t.workspace, ".guildbotics", "local", "agent-runtime", "conversations", t.command.PersonID, stringField(key, "adapter"))
	digest := digestConversation(key)
	lock, err := base.HoldLock(filepath.Join(dir, digest+".lock"), base.SharedWriteTimeout)
	if err != nil {
		return nil, t.recordError("host_conversation_unavailable")
	}
	defer lock.Release()
	path := filepath.Join(dir, digest+".json")
	data, found, err := base.ReadIfPresent(path)
	if err != nil {
		return nil, t.recordError("host_conversation_unavailable")
	}
	var previous map[string]any
	if found && (json.Unmarshal(data, &previous) != nil || previous == nil) {
		return nil, t.recordError("host_conversation_unavailable")
	}
	now := t.started.setting.now().UTC()
	if call == "resolve" {
		reason := ""
		switch policy := stringField(req, "policy"); policy {
		case "resume":
			if previous["healthy"] != true || stringField(previous, "provider_session_id") == "" {
				return nil, t.recordError("host_conversation_not_resumable")
			}
		case "fresh":
			reason = "fresh"
		case "", "auto":
			reason = rotationReason(previous, now)
		default:
			return nil, t.recordError("host_record_invalid")
		}
		record = previous
		if record == nil || reason != "" {
			generation := numeric(previous, "generation")
			if previous != nil {
				generation++
			}
			record = map[string]any{"key": key, "healthy": true, "generation": generation, "rotation_reason": reason,
				"provider_session_id": "", "provider_turn_id": "", "context_cursor": "", "last_event_id": "", "last_run_id": "",
				"provider": "", "model": "", "effective_model": "", "effective_effort": "", "turn_count": 0, "input_tokens": 0,
				"output_tokens": 0, "context_used_tokens": 0, "context_size_tokens": 0}
		}
		if model := stringField(req, "model"); model != "" {
			record["model"] = model
		}
	}
	if call == "mark_unhealthy" {
		record["healthy"], record["rotation_reason"] = false, stringField(req, "reason")
	}
	if stringField(record, "created_at") == "" {
		record["created_at"] = base.FormatRFC3339(now)
	}
	record["updated_at"] = base.FormatRFC3339(now)
	record["version"] = 1
	value, err := base.CompactJSON(record)
	if err != nil || base.AtomicWriteMode(path, []byte(value), 0o600) != nil {
		return nil, t.recordError("host_conversation_unavailable")
	}
	delete(record, "version")
	return record, nil
}

func numeric(m map[string]any, key string) float64 { n, _ := m[key].(float64); return n }

func rotationReason(record map[string]any, now time.Time) string {
	switch {
	case record["healthy"] == false:
		if reason := stringField(record, "rotation_reason"); reason != "" {
			return reason
		}
		return "unhealthy_session"
	case numeric(record, "turn_count") >= 100:
		return "turn_limit"
	case numeric(record, "input_tokens")+numeric(record, "output_tokens") >= 1_000_000:
		return "usage_limit"
	case numeric(record, "context_size_tokens") > 0 && numeric(record, "context_used_tokens")/numeric(record, "context_size_tokens") >= 0.9:
		return "context_limit"
	}
	if updated, ok := base.ParseTimestamp(stringField(record, "updated_at")); ok && now.Sub(updated) > 7*24*time.Hour {
		return "ttl_expired"
	}
	return ""
}
