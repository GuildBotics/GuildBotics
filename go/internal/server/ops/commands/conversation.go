package commands

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"path/filepath"
	"strings"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/environment"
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
	area := base.WorkspaceArea(t.workspace)
	dir := filepath.Join(conversationsDir(t.workspace, t.command.PersonID), stringField(key, "adapter"))
	digest := digestConversation(key)
	lock, err := area.HoldLock(filepath.Join(dir, digest+".lock"), base.SharedWriteTimeout)
	if err != nil {
		return nil, t.storeError(err, "host_conversation_unavailable")
	}
	defer lock.Release()
	path := filepath.Join(dir, digest+".json")
	data, found, err := area.ReadIfPresent(path)
	if err != nil {
		return nil, t.storeError(err, "host_conversation_unavailable")
	}
	var previous map[string]any
	if found {
		previous, err = readConversation(data)
		if err != nil {
			return nil, host.Refused(base.RecordDecodeError(t.lang, path, err).Error())
		}
	}
	now := t.started.setting.now().UTC()
	claude := stringField(key, "adapter") == environment.ClaudeTool
	if call == "resolve" {
		reason := ""
		if claude && previous["healthy"] == true && stringField(previous, "provider_session_id") != "" &&
			(t.claudeDisk == "" || stringField(previous, claudeDiskField) != t.claudeDisk) {
			previous["healthy"], previous["rotation_reason"] = false, "other_machine"
		}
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
		// The request carries the configured model even if the session keeps
		// a different effective model. An omitted model is its own choice.
		t.recordMu.Lock()
		t.started.cli.Tool = stringField(key, "adapter")
		t.started.cli.Model = stringField(req, "model")
		t.recordMu.Unlock()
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
	record["version"] = conversationVersion
	if claude {
		record[claudeDiskField] = t.claudeDisk
	}
	value, err := base.CompactJSON(record)
	if err == nil {
		err = area.WriteMode(path, []byte(value), 0o600)
	}
	if err != nil {
		return nil, t.storeError(err, "host_conversation_unavailable")
	}
	delete(record, "version")
	delete(record, claudeDiskField)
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
	case numeric(record, "context_size_tokens") > 0 && numeric(record, "context_used_tokens")/numeric(record, "context_size_tokens") >= 0.9:
		return "context_limit"
	}
	if updated, ok := base.ParseTimestamp(stringField(record, "updated_at")); ok && now.Sub(updated) > 7*24*time.Hour {
		return "ttl_expired"
	}
	return ""
}

// callFailure is a refused host call carried as an error.
type callFailure struct{ *host.CallError }

func (f callFailure) Error() string { return f.Message }

// saveOnRunner saves the conversation of a run on another machine: its
// provider's session files, which the runner's microVM holds, are brought
// to the Hub first, and only then is the record saved, so an interrupted
// run publishes no newer record.
func (t *turns) saveOnRunner(ctx context.Context, args jsontext.Value) (any, *host.CallError) {
	var req map[string]any
	if json.Unmarshal(args, &req) != nil {
		return nil, t.recordError("host_record_invalid")
	}
	record := objectField(req, "record")
	if !t.validConversation(objectField(record, "key")) {
		return nil, t.recordError("host_conversation_scope")
	}
	id := stringField(record, "provider_session_id")
	if id == "" || record["healthy"] != true {
		return t.conversation("save", args)
	}
	if len(id) > 255 || id == "." || id == ".." || strings.ContainsAny(id, "/\\:*\x00") {
		return nil, t.recordError("host_session_id_invalid")
	}
	saved, err := t.checkpoint(ctx, stringField(objectField(record, "key"), "adapter"), id, func() (any, error) {
		saved, failure := t.conversation("save", args)
		if failure != nil {
			return nil, callFailure{failure}
		}
		return saved, nil
	})
	if failure, ok := errors.AsType[callFailure](err); ok {
		return nil, failure.CallError
	}
	if refused, ok := errors.AsType[CallRefused](err); ok {
		return nil, t.recordError(refused.Key)
	}
	if err != nil {
		return nil, t.recordError("host_runner_session_interrupted")
	}
	if saved == nil {
		// A provider may not have written its history yet. Keep the last
		// resumable record and let the caller continue the current turn.
		return record, nil
	}
	return saved, nil
}

// conversationsDir holds the saved conversations of person, by adapter.
func conversationsDir(workspace, person string) string {
	return filepath.Join(workspace, ".guildbotics", "local", "agent-runtime", "conversations", person)
}

// ProviderSessionID is the provider session the conversation of person's
// work (kind, identity) with adapter last saved in workspace; found is
// false when it has none.
func ProviderSessionID(workspace, person, adapter, kind, identity string) (id string, found bool, err error) {
	key := map[string]any{"person_id": person, "adapter": adapter, "work_kind": kind, "work_identity": identity}
	path := filepath.Join(conversationsDir(workspace, person), adapter, digestConversation(key)+".json")
	data, present, err := base.WorkspaceArea(workspace).ReadIfPresent(path)
	if err != nil || !present {
		return "", false, err
	}
	record, err := readConversation(data)
	if err != nil {
		return "", false, base.RecordDecodeError("", path, err)
	}
	id, found = record["provider_session_id"].(string)
	return id, found, nil
}

const (
	conversationVersion = 1
	// claudeDiskField names the disk a session of Claude Code is on: no other
	// machine, and no other login there, can go on with it.
	claudeDiskField = "claude_disk"
)

func readConversation(data []byte) (map[string]any, error) {
	var record map[string]any
	if err := json.Unmarshal(data, &record); err != nil {
		return nil, err
	}
	if record["version"] != float64(conversationVersion) {
		return nil, errors.New("unsupported conversation record version")
	}
	return record, nil
}

// CheckConversation reads the saved conversation without resuming it.
func CheckConversation(data []byte) error {
	_, err := readConversation(data)
	return err
}

// handoffConversation runs after the last provider save, while both the
// source thread and the destination work are still held.
func (s *Started) handoffConversation(destinations [][2]string) error {
	if len(destinations) == 0 {
		return nil
	}
	c := s.command
	area := base.WorkspaceArea(c.Workspace)
	root := conversationsDir(c.Workspace, c.PersonID)
	adapters, err := area.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, adapter := range adapters {
		if !adapter.IsDir() {
			continue
		}
		dir := filepath.Join(root, adapter.Name())
		key := map[string]any{"person_id": c.PersonID, "adapter": adapter.Name(), "work_kind": c.WorkKind, "work_identity": c.WorkIdentity}
		source := filepath.Join(dir, digestConversation(key)+".json")
		data, found, err := area.ReadIfPresent(source)
		if err != nil {
			return err
		}
		if !found {
			continue
		}
		record, err := readConversation(data)
		if err != nil {
			return err
		}
		if stringField(record, "last_run_id") != c.RunID {
			continue
		}
		for _, work := range destinations {
			key["work_kind"], key["work_identity"] = work[0], work[1]
			record["key"] = key
			raw, err := base.EncodeJSON(record)
			if err != nil {
				return err
			}
			if err = area.WriteMode(filepath.Join(dir, digestConversation(key)+".json"), raw, 0600); err != nil {
				return err
			}
		}
		if err = area.Remove(source); err != nil {
			return err
		}
	}
	return nil
}
