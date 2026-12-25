package chat

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/integrations"
	"guildbotics/go/internal/wire"
)

func TestQueueRejectsCorruptRecordAndResetRetainsCursor(t *testing.T) {
	workspace := t.TempDir()
	s := Store{Writes: base.NewSharedWrites(t.TempDir(), workspace)}
	root := filepath.Join(workspace, ".guildbotics/state/chat_state/slack/alice")
	cursor := filepath.Join(root, "channels/C1.json")
	queue := filepath.Join(root, "pending_events/C1.json")
	thread := filepath.Join(root, "threads/C1/thread.json")
	records := map[string]string{
		cursor: `{"watermark":"old"}`,
		queue:  `null`,
		thread: `{"messages":["keep"]}`,
	}
	for path, body := range records {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := s.ReadQueue("slack", "alice", "C1"); err == nil {
		t.Fatal("corrupt queue read as empty input")
	}
	n, err := s.ResetReceive("slack", []string{"alice", "dave"}, "2026-12-11T00:00:00Z")
	if err != nil || n != 1 {
		t.Fatalf("reset %d channels: %v", n, err)
	}
	for _, path := range []string{queue, thread} {
		if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("reset retained %s: %v", path, err)
		}
	}
	value, err := os.ReadFile(cursor)
	if err != nil || string(value) != records[cursor] {
		t.Fatalf("cursor %s: %v", value, err)
	}
	for _, member := range []string{"alice", "dave"} {
		record, err := s.readRecord(filepath.Join(filepath.Dir(root), member, "receive_cutoff.json"))
		if err != nil || record["cutoff"] != "2026-12-11T00:00:00Z" {
			t.Fatalf("cutoff for %s: %v %v", member, record, err)
		}
	}
}

func TestRedeliveryAndAcknowledgementPreservePendingInput(t *testing.T) {
	workspace := t.TempDir()
	s := Store{Writes: base.NewSharedWrites(t.TempDir(), workspace)}
	first := integrations.ChatEvent{EventID: "one", ChatMessage: integrations.ChatMessage{ChannelID: "C1", ThreadID: "M1", MessageID: "M1", OccurredAt: time.Unix(1, 0)}}
	second := integrations.ChatEvent{EventID: "two", ChatMessage: integrations.ChatMessage{ChannelID: "C1", ThreadID: "M1", MessageID: "M2", OccurredAt: time.Unix(1, 0)}}
	for _, event := range []integrations.ChatEvent{second, first} {
		if err := s.receive("local", "alice", event, "strict"); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.settle("local", "alice", "C1", []string{"one"}, map[string]any{"attempt_count": 2}); err != nil {
		t.Fatal(err)
	}
	first.Text = "edited"
	if err := s.receive("local", "alice", first, "social"); err != nil {
		t.Fatal(err)
	}
	_, queue, err := s.ReadQueue("local", "alice", "C1")
	rows, decodeErr := queuedRows(queue)
	if err != nil || decodeErr != nil || len(rows) != 2 || recordText(rows[0], "event_id") != "one" ||
		recordText(rows[0], "text") != "edited" || recordNumber(rows[0]["attempt_count"]) != 2 {
		t.Fatalf("redelivery: %v %v %v", rows, err, decodeErr)
	}
	if err := s.settle("local", "alice", "C1", []string{"one"}, nil); err != nil {
		t.Fatal(err)
	}
	cursor, queue, err := s.ReadQueue("local", "alice", "C1")
	rows, decodeErr = queuedRows(queue)
	if err != nil || decodeErr != nil || len(rows) != 1 || recordText(rows[0], "event_id") != "two" || !slices.Equal(processed(cursor), []string{"one"}) {
		t.Fatalf("acknowledgement: %v %v %v %v", cursor, rows, err, decodeErr)
	}
}

func TestAdoptEffortPreservesThreadAndKeepsMessageBodiesLocal(t *testing.T) {
	workspace := t.TempDir()
	s := Store{Writes: base.NewSharedWrites(t.TempDir(), workspace)}
	path, cache, err := s.threadPaths("local", "alice", "C1", "T1")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"schema_version":999,"thread_topic":"preserve"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	subject := &wire.CommandRequestJsonInvocationWorkChat{Service: "local", ChannelID: "C1", ThreadID: "T1", EventID: "E1", SelfUserID: "owner"}
	for _, effort := range []string{"high", "default"} {
		if err := s.AdoptEffort(subject, "alice", map[string]any{"adopt_response_effort": true, "person_id": "alice",
			"selection": map[string]any{"route": "agent", "response_effort": effort}}); err != nil {
			t.Fatal(err)
		}
	}
	message := map[string]any{"message_id": "M1", "channel_id": "C1", "thread_id": "T1", "occurred_at": "2026-11-05T00:00:01Z", "text": "BODY_CANARY"}
	if err := s.saveThread("local", "alice", "C1", "T1", []map[string]any{message}, nil); err != nil {
		t.Fatal(err)
	}
	state, err := s.readRecord(path)
	if err != nil || state["effort"] != "high" || state["thread_topic"] != "preserve" ||
		recordNumber(state["schema_version"]) != base.SharedRecordSchemaVersion || state["messages"] != nil {
		t.Fatalf("shared thread: %v %v", state, err)
	}
	local, err := os.ReadFile(cache)
	if err != nil || !strings.Contains(string(local), "BODY_CANARY") {
		t.Fatalf("local cache %s: %v", local, err)
	}
}

func TestResetLockContentionAndEmptySubscriptions(t *testing.T) {
	s := Store{Writes: base.NewSharedWrites(t.TempDir(), t.TempDir())}
	s.Writes.Timeout = 0
	lock, err := base.AcquireIdentityLock(s.Writes.Identity, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	if n, err := s.ResetReceive("slack", nil, "now"); err != nil || n != 0 {
		t.Fatalf("empty reset: %d %v", n, err)
	}
	if _, err := s.ResetReceive("slack", []string{"alice"}, "now"); !busyError(err) {
		t.Fatalf("locked reset: %v", err)
	}
}

func busyError(err error) bool {
	_, ok := errors.AsType[*base.SharedWriteBusyError](err)
	return ok
}

func TestAcknowledgementRemovesWholeBatchBeyondCursorLimit(t *testing.T) {
	s := Store{Writes: base.NewSharedWrites(t.TempDir(), t.TempDir())}
	_, queue, err := s.channelFiles("local", "alice", "C1")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	var rows []map[string]any
	for i := 0; i <= queueLimit+1; i++ {
		id := fmt.Sprintf("E%03d", i)
		if i != queueLimit+1 {
			ids = append(ids, id)
		}
		rows = append(rows, map[string]any{"event_id": id, "message_id": id, "thread_id": "T1", "occurred_at": "2026-11-05T00:00:01Z"})
	}
	if err := s.Writes.Transaction(func(w *base.Writer) error { return writeRecord(w, queue, map[string]any{"events": rows}) }); err != nil {
		t.Fatal(err)
	}
	if err := s.settle("local", "alice", "C1", ids, nil); err != nil {
		t.Fatal(err)
	}
	cursor, record, err := s.ReadQueue("local", "alice", "C1")
	remaining, readErr := queuedRows(record)
	if err != nil || readErr != nil || len(remaining) != 1 || remaining[0]["event_id"] != rows[len(rows)-1]["event_id"] ||
		!slices.Equal(processed(cursor), ids[1:]) {
		t.Fatalf("remaining queue %v: %v %v", remaining, err, readErr)
	}
}

func TestInvalidPendingEventsPreserveStoredInput(t *testing.T) {
	s := Store{Writes: base.NewSharedWrites(t.TempDir(), t.TempDir())}
	_, path, err := s.channelFiles("local", "alice", "C1")
	if err != nil {
		t.Fatal(err)
	}
	for _, missing := range []string{"event_id", "message_id", "thread_id", "status"} {
		t.Run(missing, func(t *testing.T) {
			row := map[string]any{"event_id": "E1", "message_id": "M1", "thread_id": "T1", "occurred_at": "2026-11-05T00:00:01Z"}
			if missing == "status" {
				row["status"] = "invalid"
			} else {
				delete(row, missing)
			}
			if err := s.Writes.Transaction(func(w *base.Writer) error { return writeRecord(w, path, map[string]any{"events": []any{row}}) }); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.settle("local", "alice", "C1", []string{"E1"}, nil); err == nil {
				t.Fatal("invalid pending input accepted")
			}
			after, err := os.ReadFile(path)
			if err != nil || string(before) != string(after) {
				t.Fatalf("pending input was rewritten: %v", err)
			}
		})
	}
}
