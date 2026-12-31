package observability

// Device-local interactive identity and its one shared lifecycle record.

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"guildbotics/go/internal/base"
)

// InteractiveSession is the identity of one conversation of a member.
type InteractiveSession struct {
	Delivered  []string `json:"delivered,omitzero"`
	TraceID    string   `json:"trace_id"`
	PersonID   string   `json:"person_id"`
	Workspace  string   `json:"workspace"`
	Host       string   `json:"host"`
	ThreadKey  string   `json:"thread_key,omitzero"`
	StartedAt  string   `json:"started_at"`
	LastSeenAt string   `json:"last_seen_at"`
	ExpiresAt  string   `json:"expires_at"`
}

// Value is the session as serde writes it.
func (s InteractiveSession) Value() map[string]any {
	value := map[string]any{"trace_id": s.TraceID, "person_id": s.PersonID, "workspace": s.Workspace,
		"host": s.Host, "thread_key": s.ThreadKey, "started_at": s.StartedAt,
		"last_seen_at": s.LastSeenAt, "expires_at": s.ExpiresAt}
	if len(s.Delivered) > 0 {
		value["delivered"] = s.Delivered
	}
	return value
}

// InteractiveSessionFromValue reads a session.
func InteractiveSessionFromValue(v any) (InteractiveSession, error) {
	var s InteractiveSession
	err := base.DecodeJSON([]byte(compact(v)), &s)
	return s, err
}

// IdleLimit is how long a conversation may go without a member command and
// still be the same session. A client that names its conversation (thread)
// keeps it while the conversation goes on: its work between member commands
// (edits, tests, reviews) runs for an hour or two, while a break of more than
// three hours (lunch, overnight) is time it was left. A client that does not
// name it is cut after half an hour.
func IdleLimit(thread string) time.Duration {
	if thread == "" {
		return 30 * time.Minute
	}
	return 3 * time.Hour
}

// InteractiveSessions is a workspace's conversations.
type InteractiveSessions struct {
	root string
}

func (s InteractiveSessions) area() base.Area { return base.WorkspaceArea(s.root) }

// SessionCommand is a member command that ended in a conversation.
type SessionCommand struct {
	Command    string
	Status     string
	Attributes map[string]string
	Now        string
}

// OpenInteractiveSessions is the workspace's conversations.
func OpenInteractiveSessions(workspace string) InteractiveSessions {
	return InteractiveSessions{root: workspace}
}

// InteractiveTraceRecord is the local record of conversations still open.
const InteractiveTraceRecord = "local/run/interactive_trace_state.json"

// readInteractiveState keeps the readable sessions even if another entry is
// malformed. Offline check reports the error instead of losing the entry.
func readInteractiveState(data []byte) (map[string]InteractiveSession, error) {
	sessions := map[string]InteractiveSession{}
	value, err := base.ParseJSON(data)
	if err != nil {
		return sessions, err
	}
	entries, ok := asObject(get(value, "sessions"))
	if !ok {
		return sessions, errors.New("expected an interactive sessions object")
	}
	var invalid error
	for key, entry := range entries {
		session, err := InteractiveSessionFromValue(entry)
		if err == nil {
			sessions[key] = session
		} else if invalid == nil {
			invalid = fmt.Errorf("invalid interactive session: %w", err)
		}
	}
	return sessions, invalid
}

// CheckInteractiveState reads the saved sessions without renewing them.
func CheckInteractiveState(data []byte) error {
	_, err := readInteractiveState(data)
	return err
}

// StartOrTouch is the conversation of the member's client, kept alive until
// idle after now. The local state is also changed under the caller's
// workspace lock: simultaneous commands must select the same conversation
// identity. The returned delivery list precedes this call.
func (s InteractiveSessions) StartOrTouch(writer *base.Writer, person, host, thread string, now time.Time, idle time.Duration, delivered ...string) (InteractiveSession, error) {
	path := filepath.Join(s.root, ".guildbotics", filepath.FromSlash(InteractiveTraceRecord))
	if err := writer.Check(path); err != nil {
		return InteractiveSession{}, err
	}
	data, _, err := s.area().ReadIfPresent(path)
	if err != nil {
		return InteractiveSession{}, err
	}
	sessions, _ := readInteractiveState(data)
	for key, session := range sessions {
		if expires, ok := parseRFC3339(session.ExpiresAt); !ok || expires.Before(now) {
			delete(sessions, key)
		}
	}
	workspace := s.root
	key := strings.Join([]string{workspace, person, host, thread}, "\x00")
	session, ok := sessions[key]
	if !ok {
		session = InteractiveSession{TraceID: newID(), PersonID: person, Workspace: workspace, Host: host,
			ThreadKey: thread, StartedAt: base.FormatRFC3339(now)}
	}
	session.LastSeenAt = base.FormatRFC3339(now)
	session.ExpiresAt = base.FormatRFC3339(now.Add(idle))
	updated := session
	for _, name := range delivered {
		if !slices.Contains(updated.Delivered, name) {
			updated.Delivered = append(updated.Delivered, name)
		}
	}
	sessions[key] = updated
	state := map[string]any{}
	for key, session := range sessions {
		state[key] = session.Value()
	}
	return session, writer.WriteJSON(path, map[string]any{"sessions": state})
}

// Record records that a member command ended in the conversation, and
// answers the conversation's shared record.
func (s InteractiveSessions) Record(writer *base.Writer, session InteractiveSession, ended SessionCommand, redactor Redactor) (map[string]any, error) {
	if err := checkedID(session.TraceID); err != nil {
		return nil, err
	}
	path := filepath.Join(s.root, ".guildbotics/state/sessions", session.TraceID+".json")
	if err := writer.Check(path); err != nil {
		return nil, err
	}
	data, present, err := s.area().ReadIfPresent(path)
	if err != nil {
		return nil, err
	}
	record := map[string]any{}
	if present {
		value, err := base.ParseJSON(data)
		if err != nil {
			return nil, err
		}
		if object, ok := value.(map[string]any); ok {
			record = object
		}
	}
	merged := map[string]string{}
	if attributes, ok := record["attributes"].(map[string]any); ok {
		for k, v := range attributes {
			text, ok := v.(string)
			if !ok {
				merged = map[string]string{}
				break
			}
			merged[k] = text
		}
	}
	target := map[string]string{}
	for k, v := range ended.Attributes {
		if strings.HasPrefix(k, "target.") {
			target[k] = v
		}
	}
	// Keep the action with the target it describes.
	if merged["target.url"] == "" {
		firstSeen(merged, target, redactor)
	}
	// A conversation may work on several tickets and pull requests: each one
	// it worked on (not only read) is kept once in `targets`, with when it
	// was first and last worked on, so each gets only its part.
	targets, _ := record["targets"].([]any)
	url := redactor.Text(target["target.url"])
	if url != "" && target["target.action"] != "inspected" {
		found := false
		for _, t := range targets {
			if eqStr(get(t, "target.url"), url) {
				t.(map[string]any)["last_at"] = ended.Now
				found = true
				break
			}
		}
		if !found {
			entry := map[string]string{}
			firstSeen(entry, target, redactor)
			entry["first_at"], entry["last_at"] = ended.Now, ended.Now
			targets = append(targets, strMapValue(entry))
		}
	}
	if asText(record["command"]) == "" {
		record["command"] = ended.Command
	}
	if asText(record["started_at"]) == "" {
		record["started_at"] = session.StartedAt
	}
	record["schema_version"] = base.SharedRecordSchemaVersion
	record["trace_id"] = session.TraceID
	record["person_id"] = session.PersonID
	record["source"] = "interactive"
	record["last_seen_at"] = ended.Now
	record["status"] = ended.Status
	record["attributes"] = strMapValue(merged)
	if len(targets) > 0 {
		record["targets"] = targets
	}
	return record, writer.WriteJSON(path, record)
}

// ListBetween is the conversations that overlap the window.
func (s InteractiveSessions) ListBetween(start, end time.Time) ([]any, error) {
	var records []any
	for _, path := range readableChildren(s.area(), filepath.Join(s.root, ".guildbotics/state/sessions")) {
		if !hasExtension(path, "json") {
			continue
		}
		data, ok := readable(s.area(), path)
		if !ok {
			continue
		}
		v, err := base.ParseJSON(data)
		if err != nil {
			continue
		}
		started, ok := timestamp(v, "started_at")
		seen, seenOK := timestamp(v, "last_seen_at")
		if ok && !started.After(end) && seenOK && !seen.Before(start) {
			records = append(records, v)
		}
	}
	return records, nil
}
