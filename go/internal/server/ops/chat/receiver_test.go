package chat

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/integrations"
	"guildbotics/go/internal/integrations/chattest"
)

func TestBackfillUsesTimeWindowsAndDisablesMissingThread(t *testing.T) {
	workspace := t.TempDir()
	store := Store{Writes: base.NewSharedWrites(t.TempDir(), workspace)}
	file := filepath.Join(workspace, ".guildbotics", "local", "services", "chat", "C1.jsonl")
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	history := []byte(`{"message_id":"M2","thread_id":"M1","occurred_at":"2026-11-05T00:01:01Z","author":"owner"}
{"message_id":"M1","thread_id":"M1","occurred_at":"2026-11-05T00:01:00Z","author":"owner"}
{"message_id":"M0","thread_id":"M0","occurred_at":"2026-11-05T00:00:30Z","author":"owner"}
{"message_id":"M3","thread_id":"M1","occurred_at":"2026-11-05T00:01:01Z","author":"owner"}
`)
	for i := range 100 {
		history = fmt.Appendf(history, `{"message_id":"older-%d","thread_id":"M1","occurred_at":"2026-11-05T00:00:59Z","author":"owner"}`+"\n", i)
	}
	if err := os.WriteFile(file, history, 0o600); err != nil {
		t.Fatal(err)
	}
	client, err := integrations.NewFactory(integrations.Config{ChatProvider: "local", PersonID: "alice", Workspace: workspace}, nil).ChatService()
	if err != nil {
		t.Fatal(err)
	}
	chat := chattest.New(client)
	chat.Fail("thread", "gone", base.ErrServiceNotFound)
	if _, err := store.ResetReceive("local", []string{"alice"}, "2026-11-05T00:01:00Z"); err != nil {
		t.Fatal(err)
	}
	for _, thread := range []string{"M1", "gone"} {
		if err := store.saveThread("local", "alice", "C1", thread, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	r := receiver{store: store, chat: chat, service: "local", person: "alice"}
	now, _ := time.Parse(time.RFC3339, "2026-11-05T00:02:00Z")
	if err := r.backfill(t.Context(), subscription{ID: "C1"}, now); err != nil {
		t.Fatal(err)
	}
	_, queue, err := store.ReadQueue("local", "alice", "C1")
	rows, readErr := queuedRows(queue)
	var messages []string
	for _, row := range rows {
		messages = append(messages, recordText(row, "message_id"))
	}
	if err != nil || readErr != nil || !slices.Equal(messages, []string{"M2", "M3"}) {
		t.Fatalf("backfill received %v: %v %v", messages, err, readErr)
	}
	state, _, err := store.thread("local", "alice", "C1", "gone")
	if err != nil || state["backfill_disabled_reason"] != "thread_not_found" {
		t.Fatalf("missing thread %v: %v", state, err)
	}
}

func TestBackfillUntrackedReplies(t *testing.T) {
	for _, reset := range []bool{false, true} {
		t.Run(fmt.Sprintf("reset=%t", reset), func(t *testing.T) {
			room := newRoom(t)
			_, chat := room.member("alice")
			root := line("root", "root", "report", 1)
			root["author"] = "alice"
			room.say(root, line("old", "root", "@alice old", 9), line("new", "root", "@alice new", 11))
			if reset {
				if _, err := room.store.ResetReceive("local", []string{"alice"}, "2026-11-05T00:00:10Z"); err != nil {
					t.Fatal(err)
				}
			}
			r := receiver{store: room.store, chat: chat, service: "local", person: "alice"}
			now := time.Date(2026, 11, 5, 1, 0, 10, 0, time.UTC)
			if reset {
				now = now.Add(-time.Minute)
			}
			if err := r.backfill(t.Context(), subscription{ID: "C1"}, now); err != nil {
				t.Fatal(err)
			}
			check := func() {
				_, rows := room.queue("alice")
				if len(rows) != 1 || recordText(rows[0], "message_id") != "new" {
					t.Fatalf("queued %v", rows)
				}
			}
			check()
			room.receive("alice", "", "root", "new")
			check()
		})
	}
}

func TestBackfillRetriesUntrackedReplyAfterThreadReadFails(t *testing.T) {
	room := newRoom(t)
	_, chat := room.member("alice")
	r := receiver{store: room.store, chat: chat, service: "local", person: "alice"}
	now := time.Date(2026, 11, 5, 1, 0, 5, 0, time.UTC)
	r.startedAt = now
	read := func(at time.Time) error { return r.backfill(t.Context(), subscription{ID: "C1"}, at) }
	room.say(line("root", "root", "report", 1))
	room.add(line("reply", "root", "@alice check", 10), line("later", "later", "later", 50))
	chat.Fail("thread", "root", os.ErrPermission)
	if err := read(now); err != os.ErrPermission {
		t.Fatalf("thread read: %v", err)
	}
	chat.Fail("thread", "root", nil)
	if err := read(now.Add(10 * time.Minute)); err != nil {
		t.Fatal(err)
	}
	_, rows := room.queue("alice")
	if !slices.ContainsFunc(rows, func(row map[string]any) bool { return recordText(row, "message_id") == "reply" }) {
		t.Fatalf("retry queued %v", rows)
	}
}
