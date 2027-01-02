package chat

import (
	"os"
	"slices"
	"testing"
	"time"
)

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
