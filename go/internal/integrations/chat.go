package integrations

import (
	"context"
	"encoding/json/jsontext"
	"time"

	"guildbotics/go/internal/base"
)

// Chat data and operations, the same whichever provider is behind them.

// ChatIdentity is the account a member posts as.
type ChatIdentity struct {
	UserID      string
	DisplayName string
	Workspace   string
}

// CredentialStatus is how a credential check ended.
type CredentialStatus string

const (
	CredentialOK           CredentialStatus = "ok"
	CredentialFailed       CredentialStatus = "failed"
	CredentialUnconfigured CredentialStatus = "unconfigured"
)

// CredentialCheck is one credential's check: a failure carries its locale
// key in Error and the key's safe arguments.
type CredentialCheck struct {
	Name      string
	Status    CredentialStatus
	Error     string
	ErrorArgs map[string]string
}

// ChatMessageRef is a message a link names.
type ChatMessageRef struct {
	ChannelID string
	MessageID string
	ThreadID  string
}

// ChatMessage is a message as a provider read it. OccurredAt keeps the
// offset it was recorded with; AuthorID is empty when no author is named.
type ChatMessage struct {
	ChannelID    string
	MessageID    string
	ThreadID     string
	OccurredAt   time.Time
	AuthorID     string
	Text         string
	Mentions     []string
	IsBotMessage bool
}

// MessagePosition orders messages: the UTC time at a fixed microsecond
// width, a space, then the opaque message ID. Positions compare as bytes.
func MessagePosition(occurredAt time.Time, messageID string) string {
	return base.FormatUTC(occurredAt, "2006-01-02T15:04:05.000000Z") + " " + messageID
}

func (m ChatMessage) Position() string { return MessagePosition(m.OccurredAt, m.MessageID) }

// ChatEvent is a message as an event: Status is the workflow status the
// message carries, which stays inside the host.
type ChatEvent struct {
	ChatMessage
	EventID       string
	IsThreadReply bool
	Status        *base.WorkflowStatus
}

// Payload is the event as the guest receives it, without its status. The
// time keeps its recorded offset, written "+00:00" for UTC, with six
// fractional digits only when its microseconds are not zero.
func (e ChatEvent) Payload() jsontext.Value {
	fraction := base.FractionNone
	if e.OccurredAt.Nanosecond()/1000 != 0 {
		fraction = base.FractionMicros
	}
	mentions := e.Mentions
	if mentions == nil {
		mentions = []string{}
	}
	payload, err := base.EncodeJSON(struct {
		EventID       string   `json:"event_id"`
		ChannelID     string   `json:"channel_id"`
		MessageID     string   `json:"message_id"`
		ThreadID      string   `json:"thread_id"`
		OccurredAt    string   `json:"occurred_at"`
		AuthorID      string   `json:"author_id"`
		Text          string   `json:"text"`
		Mentions      []string `json:"mentions"`
		IsBotMessage  bool     `json:"is_bot_message"`
		IsThreadReply bool     `json:"is_thread_reply"`
	}{e.EventID, e.ChannelID, e.MessageID, e.ThreadID, base.FormatRFC3339Opts(e.OccurredAt, fraction, false),
		e.AuthorID, e.Text, mentions, e.IsBotMessage, e.IsThreadReply})
	if err != nil {
		panic(err) // strings, bools and a list of strings
	}
	return payload
}

// ChatEventPage is one page of events; Cursor reads the next, and is empty
// on the last page.
type ChatEventPage struct {
	Events []ChatEvent
	Cursor string
}

// ChatPostResult is the message a post made.
type ChatPostResult struct {
	ChannelID  string
	MessageID  string
	ThreadID   string
	OccurredAt time.Time
}

// DefaultEventLimit is the page size callers use unless they need another.
const DefaultEventLimit = 100

// ChannelEventsQuery reads a channel's root messages from Cursor, within
// Since and Until (both included, a zero time is no bound), Limit at a time.
type ChannelEventsQuery struct {
	Cursor string
	Since  time.Time
	Until  time.Time
	Limit  int
}

// ChatService is one member's chat, already bound to its member by the
// factory. Its operations fail with a *base.ServiceError; an empty page is
// returned only when there is nothing to read.
type ChatService interface {
	BotIdentity(ctx context.Context) (ChatIdentity, error)
	CheckCredentials(ctx context.Context) ([]CredentialCheck, error)
	// SelfUserID is the user ID of the service account the roster names.
	SelfUserID(account base.ActorName) string
	ParseMessageURL(url string) (ChatMessageRef, error)
	// MentionedUserIDs lists each mentioned account once, in order of first
	// appearance.
	MentionedUserIDs(text string) []string
	ListChannelEvents(ctx context.Context, channel string, query ChannelEventsQuery) (ChatEventPage, error)
	// ListThreadEvents reads a thread with its root; a missing thread is
	// not found.
	ListThreadEvents(ctx context.Context, channel, thread, cursor string, limit int) (ChatEventPage, error)
	// ResolveChannelID is the ID of the channel named name, found false
	// when there is none.
	ResolveChannelID(ctx context.Context, name string) (id string, found bool, err error)
	// PostMessage posts text, as a reply when thread is not empty.
	PostMessage(ctx context.Context, channel, text, thread string, options ChatPostOptions) (ChatPostResult, error)
	// AddReaction adds the member's reaction; adding it again changes nothing.
	AddReaction(ctx context.Context, channel, message string, reaction base.SemanticReaction) error
	// NormalizeParticipantText writes the provider's mentions as @labels.
	NormalizeParticipantText(text string, labels map[string]string) string
	// RenderParticipantText writes @labels as the provider's mentions.
	RenderParticipantText(text string, labels map[string]string) string
}

// EventListener is one provider connection. Queued events survive
// reconnects, Stop and Start.
type EventListener interface {
	// Terminated is whether reception ended other than by an authentication
	// failure; a disconnection between retries is not an end.
	Terminated() bool
	Connected() bool
	AuthFailed() bool
	Start(ctx context.Context) error
	Stop(ctx context.Context) error
	// DrainEvents takes the queued events, in position order.
	DrainEvents() []ChatEvent
}

type ChatPostOptions struct {
	Status *base.WorkflowStatus
	Images []ChatImage
	// Recheck pending instructions after a remote upload, before publishing.
	AfterUpload func() error
}

type ChatImage struct {
	Name string `json:"name"`
	Data []byte `json:"data"`
}
