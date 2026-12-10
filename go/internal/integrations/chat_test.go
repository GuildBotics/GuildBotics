package integrations_test

import (
	"encoding/json/jsontext"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/integrations"
)

func message(t *testing.T, occurredAt, id string) integrations.ChatMessage {
	t.Helper()
	at, err := base.ParseRFC3339(occurredAt)
	if err != nil {
		t.Fatal(err)
	}
	return integrations.ChatMessage{ChannelID: "channel", MessageID: id, ThreadID: "root", OccurredAt: at,
		Text: "hello 🦀", Mentions: []string{"someone"}, IsBotMessage: true}
}

// Positions are UTC at a fixed microsecond width, so they compare as bytes
// in time order, and the opaque ID breaks ties.
func TestPositionsUseUTCMicrosecondsAndOpaqueIDTiebreaks(t *testing.T) {
	t.Parallel()
	a := message(t, "2026-11-04T09:00:00.000001+09:00", "10")
	b := message(t, "2026-11-04T00:00:00.000001Z", "2")
	if got := a.Position(); got != "2026-11-04T00:00:00.000001Z 10" {
		t.Errorf("position %q", got)
	}
	if a.Position() >= b.Position() {
		t.Errorf("%q does not come before %q", a.Position(), b.Position())
	}
	if got := message(t, "2026-11-04T00:00:00Z", "id").Position(); got != "2026-11-04T00:00:00.000000Z id" {
		t.Errorf("position %q", got)
	}
}

// The guest's event keeps the recorded offset, writes microseconds only
// when there are some, and never carries the status.
func TestThePayloadHasTheGuestShapeKeepsTheRecordedOffsetAndStatusInternal(t *testing.T) {
	t.Parallel()
	status, ok := base.WorkflowStatusFromPayload(
		jsontext.Value(`{"kind":"workflow_error","reason":"asking","person_id":"alice"}`))
	if !ok {
		t.Fatal("the status was not read")
	}
	for _, c := range []struct{ recorded, written string }{
		{"2026-11-04T00:00:00Z", "2026-11-04T00:00:00+00:00"},
		{"2026-11-04T00:00:00.1Z", "2026-11-04T00:00:00.100000+00:00"},
		{"2026-11-04T09:00:00+09:00", "2026-11-04T09:00:00+09:00"},
		{"2026-11-04T09:00:00.1+09:00", "2026-11-04T09:00:00.100000+09:00"},
		{"2026-11-03T20:30:00-03:30", "2026-11-03T20:30:00-03:30"},
	} {
		event := integrations.ChatEvent{ChatMessage: message(t, c.recorded, "reply"), EventID: "event",
			IsThreadReply: true, Status: &status}
		want := `{"event_id":"event","channel_id":"channel","message_id":"reply","thread_id":"root","occurred_at":"` +
			c.written + `","author_id":"","text":"hello 🦀","mentions":["someone"],"is_bot_message":true,"is_thread_reply":true}`
		if got := string(event.Payload()); got != want {
			t.Errorf("payload of %s:\n got %s\nwant %s", c.recorded, got, want)
		}
		utc := event.ChatMessage
		utc.OccurredAt = utc.OccurredAt.In(time.UTC)
		if event.Position() != utc.Position() {
			t.Errorf("position %q depends on the offset", event.Position())
		}
	}
}
