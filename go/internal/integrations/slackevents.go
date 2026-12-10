package integrations

import (
	"encoding/json/jsontext"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"guildbotics/go/internal/base"
)

// Slack's messages as chat events.

var slackMention = regexp.MustCompile(`<@([A-Z0-9]+)(?:\|[^>]+)?>`)

// slackMentions lists each mentioned user once, in order of first mention.
func slackMentions(text string) []string {
	mentions := []string{}
	for _, match := range slackMention.FindAllStringSubmatch(text, -1) {
		if !slices.Contains(mentions, match[1]) {
			mentions = append(mentions, match[1])
		}
	}
	return mentions
}

// slackTime reads a message timestamp, seconds and up to six fractional
// digits of which the first six count, in UTC.
func slackTime(ts string) (time.Time, error) {
	secondsText, fraction, _ := strings.Cut(ts, ".")
	seconds, err := strconv.ParseInt(secondsText, 10, 64)
	if runes := []rune(fraction); len(runes) > 6 {
		fraction = string(runes[:6])
	}
	if err != nil || strings.Trim(fraction, "0123456789") != "" {
		return time.Time{}, base.ErrServiceInvalidResult
	}
	micros, _ := strconv.Atoi(fraction + strings.Repeat("0", 6-len(fraction)))
	return time.Unix(seconds, int64(micros)*1000).UTC(), nil
}

// slackTS writes t as a message timestamp, with six fractional digits.
func slackTS(t time.Time) string {
	return fmt.Sprintf("%d.%06d", t.Unix(), t.Nanosecond()/1000)
}

const statusEventType = "guildbotics.workflow_status"

// slackMetadata carries status in a message's metadata.
func slackMetadata(status base.WorkflowStatus) jsontext.Value {
	metadata, err := base.EncodeJSON(struct {
		EventType    string         `json:"event_type"`
		EventPayload jsontext.Value `json:"event_payload"`
	}{statusEventType, status.Payload()})
	if err != nil {
		panic(err) // a string and a payload that was written
	}
	return metadata
}

// slackEvent is raw as an event of channel, false for a kind of message
// that is no conversation, and an error for a bad timestamp.
func slackEvent(channel string, raw map[string]any) (ChatEvent, bool, error) {
	subtype := text(raw, "subtype")
	if !slices.Contains([]string{"", "bot_message", "file_share", "me_message", "thread_broadcast"}, subtype) {
		return ChatEvent{}, false, nil
	}
	ts := text(raw, "ts")
	occurredAt, err := slackTime(ts)
	if err != nil {
		return ChatEvent{}, false, err
	}
	thread := text(raw, "thread_ts")
	if thread == "" {
		thread = ts
	}
	var status *base.WorkflowStatus
	if metadata := raw["metadata"]; text(metadata, "event_type") == statusEventType {
		status = statusOf(metadata.(map[string]any)["event_payload"])
	}
	body := text(raw, "text")
	return ChatEvent{
		ChatMessage: ChatMessage{
			ChannelID:    channel,
			MessageID:    ts,
			ThreadID:     thread,
			OccurredAt:   occurredAt,
			AuthorID:     text(raw, "user"),
			Text:         body,
			Mentions:     slackMentions(body),
			IsBotMessage: text(raw, "bot_id") != "" || subtype == "bot_message",
		},
		EventID:       channel + ":" + ts,
		IsThreadReply: thread != ts,
		Status:        status,
	}, true, nil
}

// statusOf is the workflow status a parsed JSON value carries, or nil.
func statusOf(payload any) *base.WorkflowStatus {
	value, err := base.CompactJSON(payload)
	if err != nil {
		return nil
	}
	status, ok := base.WorkflowStatusFromPayload(jsontext.Value(value))
	if !ok {
		return nil
	}
	return &status
}
