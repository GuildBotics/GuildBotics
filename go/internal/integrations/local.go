package integrations

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/jsontext"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"guildbotics/go/internal/base"
)

// The local chat keeps each channel as JSONL under the workspace's
// .guildbotics/local/services/chat. It does not
// imitate any service: its actors are local-<person_id>, its message IDs
// UUIDs, its links local://chat/<channel>/<message>.

// localWrites holds every local post and reaction of the process, so a
// post's time follows the channel's latest.
var localWrites sync.Mutex

type localChat struct {
	area                 base.Area
	root, actor, display string
}

// localChatDir holds the channels of workspace.
func localChatDir(workspace string) string {
	return filepath.Join(workspace, ".guildbotics", "local", "services", "chat")
}

// localFailure is ErrServiceFailed, telling what to change where a link kept
// a channel from being read or written.
func localFailure(err error) error {
	if base.IsManagedLink(err) {
		return fmt.Errorf("%w: %w", base.ErrServiceFailed, err)
	}
	return base.ErrServiceFailed
}

func newLocalChat(workspace, actor, display string) *localChat {
	return &localChat{base.WorkspaceArea(workspace), localChatDir(workspace), actor, display}
}

// channelPath is the file of channel c: names other than [A-Za-z0-9_.-]+,
// "." and ".." are not found.
func channelPath(root, c string) (string, error) {
	if c == "" || c == "." || c == ".." || strings.TrimLeft(c, localChannelBytes) != "" {
		return "", base.ErrServiceNotFound
	}
	return filepath.Join(root, c+".jsonl"), nil
}

const localChannelBytes = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_.-"

type localRecordReason string

func (e localRecordReason) Error() string { return e.DecodeReason("") }

func (e localRecordReason) DecodeReason(language string) string {
	return base.T(language, string(e))
}

// parseLocalRecord is a line of a channel, a message or a reaction to one,
// when it names a message ID and, unless it is a reaction, a valid time;
// any other line is skipped alone.
func parseLocalRecord(line []byte) (map[string]any, error) {
	value, err := base.ParseJSON(line)
	if err != nil {
		return nil, err
	}
	record, _ := value.(map[string]any)
	if _, named := record["message_id"].(string); !named {
		return nil, localRecordReason("runtime.decode.local_chat_message_id")
	}
	if !isReaction(record) {
		occurredAt, _ := record["occurred_at"].(string)
		if _, err := base.ParseRFC3339(occurredAt); err != nil {
			return nil, localRecordReason("runtime.decode.local_chat_occurred_at")
		}
	}
	return record, nil
}

// CheckLocalChat reads every saved message and reaction with the channel reader.
func CheckLocalChat(data []byte) error {
	lineNumber := 0
	for line := range bytes.SplitSeq(data, []byte{'\n'}) {
		lineNumber++
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		if _, err := parseLocalRecord(line); err != nil {
			return base.LineDecodeError(lineNumber, err)
		}
	}
	return nil
}

func isReaction(record map[string]any) bool {
	_, reaction := record["reaction"]
	return reaction
}

// localEvent is a message record r of channel c as an event.
func localEvent(r map[string]any, c string) ChatEvent {
	id, thread, body := text(r, "message_id"), text(r, "thread_id"), text(r, "text")
	if thread == "" {
		thread = id
	}
	occurredAt, _ := base.ParseRFC3339(text(r, "occurred_at"))
	bot, _ := r["bot"].(bool)
	return ChatEvent{
		ChatMessage: ChatMessage{
			ChannelID:    c,
			MessageID:    id,
			ThreadID:     thread,
			OccurredAt:   occurredAt,
			AuthorID:     text(r, "author"),
			Text:         body,
			Mentions:     localMentions(body),
			IsBotMessage: bot,
		},
		EventID:       c + ":" + id,
		IsThreadReply: id != thread,
		Status:        statusOf(r["status"]),
	}
}

// localMentions lists each @name of lowercase letters, digits, "_" and "-"
// once, in order of first mention.
func localMentions(s string) []string {
	mentions := []string{}
	for _, part := range strings.Split(s, "@")[1:] {
		end := strings.IndexFunc(part, func(c rune) bool {
			return !('a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '_' || c == '-')
		})
		if end < 0 {
			end = len(part)
		}
		if name := part[:end]; name != "" && !slices.Contains(mentions, name) {
			mentions = append(mentions, name)
		}
	}
	return mentions
}

// localMessage is a message with the reactions recorded after it.
type localMessage struct {
	event     ChatEvent
	reactions [][2]any
}

// messages are channel c's messages in position order: a later line of the
// same message ID replaces it, and a missing file has none.
func (l *localChat) messages(c string) ([]localMessage, error) {
	path, err := channelPath(l.root, c)
	if err != nil {
		return nil, err
	}
	data, present, err := l.area.ReadIfPresent(path)
	if err != nil {
		return nil, localFailure(err)
	}
	if !present {
		return nil, nil
	}
	found := map[string]*localMessage{}
	for line := range bytes.SplitSeq(data, []byte("\n")) {
		record, err := parseLocalRecord(line)
		if err != nil {
			continue
		}
		id := text(record, "message_id")
		if !isReaction(record) {
			found[id] = &localMessage{event: localEvent(record, c)}
		} else if message := found[id]; message != nil {
			message.reactions = append(message.reactions, [2]any{record["reaction"], record["author"]})
		}
	}
	messages := make([]localMessage, 0, len(found))
	for _, id := range slices.Sorted(maps.Keys(found)) {
		messages = append(messages, *found[id])
	}
	slices.SortStableFunc(messages, func(a, b localMessage) int {
		return cmp.Compare(a.event.Position(), b.event.Position())
	})
	return messages, nil
}

func (l *localChat) append(c string, record any) error {
	path, err := channelPath(l.root, c)
	if err != nil {
		return err
	}
	line, err := base.EncodeJSON(record)
	if err != nil {
		return base.ErrServiceFailed
	}
	file, err := l.area.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return localFailure(err)
	}
	_, err = file.Write(append(line, '\n'))
	if closeErr := file.Close(); err != nil || closeErr != nil {
		return base.ErrServiceFailed
	}
	return nil
}

// localPage is the page of events from cursor, a count of ASCII digits.
func localPage(events []ChatEvent, cursor string, limit int) (ChatEventPage, error) {
	if cursor == "" {
		cursor = "0"
	}
	start, err := strconv.ParseUint(cursor, 10, 64)
	if err != nil {
		return ChatEventPage{}, base.ErrServiceInvalidContinuation
	}
	if start >= uint64(len(events)) {
		return ChatEventPage{Events: []ChatEvent{}}, nil
	}
	end := min(int(start)+limit, len(events))
	page := ChatEventPage{Events: events[start:end]}
	if end < len(events) {
		page.Cursor = strconv.Itoa(end)
	}
	return page, nil
}

func (l *localChat) events(c string, keep func(ChatEvent) bool) ([]ChatEvent, error) {
	messages, err := l.messages(c)
	if err != nil {
		return nil, err
	}
	events := []ChatEvent{}
	for _, message := range messages {
		if keep(message.event) {
			events = append(events, message.event)
		}
	}
	return events, nil
}

func (l *localChat) BotIdentity(context.Context) (ChatIdentity, error) {
	return ChatIdentity{l.actor, l.display, "local"}, nil
}

func (l *localChat) CheckCredentials(context.Context) ([]CredentialCheck, error) {
	return []CredentialCheck{}, nil
}

func (l *localChat) ParseMessageURL(link string) (ChatMessageRef, error) {
	u, err := base.ParseURL(link)
	if err != nil {
		return ChatMessageRef{}, base.ErrServiceNotFound
	}
	c, message, found := strings.Cut(strings.Trim(u.Path(), "/"), "/")
	if !found || u.Scheme() != "local" || u.Host() != "chat" || message == "" {
		return ChatMessageRef{}, base.ErrServiceNotFound
	}
	if _, err := channelPath(l.root, c); err != nil {
		return ChatMessageRef{}, err
	}
	return ChatMessageRef{c, message, queryValue(u, "thread", message)}, nil
}

func (l *localChat) MentionedUserIDs(text string) []string { return localMentions(text) }

func (l *localChat) ListChannelEvents(_ context.Context, c string, query ChannelEventsQuery) (ChatEventPage, error) {
	latest := map[string]time.Time{}
	events, err := l.events(c, func(e ChatEvent) bool {
		if e.IsThreadReply {
			if e.OccurredAt.After(latest[e.ThreadID]) {
				latest[e.ThreadID] = e.OccurredAt
			}
			return false
		}
		return (query.Since.IsZero() || !e.OccurredAt.Before(query.Since)) &&
			(query.Until.IsZero() || !e.OccurredAt.After(query.Until))
	})
	if err != nil {
		return ChatEventPage{}, err
	}
	for i, e := range events {
		events[i].LatestReply = latest[e.ThreadID]
	}
	return localPage(events, query.Cursor, query.Limit)
}

func (l *localChat) ListThreadEvents(_ context.Context, c, thread, cursor string, limit int) (ChatEventPage, error) {
	events, err := l.events(c, func(e ChatEvent) bool { return e.ThreadID == thread })
	if err != nil {
		return ChatEventPage{}, err
	}
	if !slices.ContainsFunc(events, func(e ChatEvent) bool { return e.MessageID == thread }) {
		return ChatEventPage{}, base.ErrServiceNotFound
	}
	return localPage(events, cursor, limit)
}

func (l *localChat) ResolveChannelID(_ context.Context, name string) (string, bool, error) {
	name = strings.TrimLeft(strings.TrimSpace(name), "#")
	path, err := channelPath(l.root, name)
	if err != nil {
		return "", false, nil
	}
	if _, err := l.area.Stat(path); base.IsManagedLink(err) {
		return "", false, localFailure(err)
	} else if err != nil {
		return "", false, nil
	}
	return name, true, nil
}

// PostMessage posts now, or a microsecond after the channel's latest
// message when that is not earlier, so posts keep their order.
func (l *localChat) PostMessage(_ context.Context, c, body, thread string, options ChatPostOptions) (ChatPostResult, error) {
	status, images := options.Status, options.Images
	localWrites.Lock()
	defer localWrites.Unlock()
	messages, err := l.messages(c)
	if err != nil {
		return ChatPostResult{}, err
	}
	now := time.Now().UTC()
	if len(messages) > 0 {
		latest := slices.MaxFunc(messages, func(a, b localMessage) int {
			return a.event.OccurredAt.Compare(b.event.OccurredAt)
		}).event.OccurredAt
		if !now.After(latest) {
			now = latest.Add(time.Microsecond)
		}
	}
	id := strings.ReplaceAll(uuid.NewString(), "-", "")
	if thread == "" {
		thread = id
	}
	var payload jsontext.Value
	if status != nil {
		payload = status.Payload()
	}
	err = l.append(c, struct {
		MessageID  string         `json:"message_id"`
		ThreadID   string         `json:"thread_id"`
		OccurredAt string         `json:"occurred_at"`
		Author     string         `json:"author"`
		Text       string         `json:"text"`
		Bot        bool           `json:"bot"`
		Status     jsontext.Value `json:"status,omitzero"`
		Images     []ChatImage    `json:"images,omitempty"`
	}{id, thread, base.FormatRFC3339(now), l.actor, body, true, payload, images})
	if err != nil {
		return ChatPostResult{}, err
	}
	return ChatPostResult{c, id, thread, now}, nil
}

// AddReaction records the member's reaction once, to a message there is.
func (l *localChat) AddReaction(_ context.Context, c, message string, reaction base.SemanticReaction) error {
	localWrites.Lock()
	defer localWrites.Unlock()
	messages, err := l.messages(c)
	if err != nil {
		return err
	}
	index := slices.IndexFunc(messages, func(m localMessage) bool { return m.event.MessageID == message })
	if index < 0 {
		return base.ErrServiceNotFound
	}
	if slices.Contains(messages[index].reactions, [2]any{string(reaction), l.actor}) {
		return nil
	}
	return l.append(c, struct {
		MessageID string                `json:"message_id"`
		Reaction  base.SemanticReaction `json:"reaction"`
		Author    string                `json:"author"`
	}{message, reaction, l.actor})
}

var localLabel = regexp.MustCompile(`@([a-z0-9_-]+)`)

func (l *localChat) NormalizeParticipantText(text string, labels map[string]string) string {
	return localLabel.ReplaceAllStringFunc(text, func(match string) string {
		if label, ok := labels[match[1:]]; ok {
			return "@" + label
		}
		return "@participant"
	})
}

// RenderParticipantText writes each @label as the first ID, in ID order,
// that it labels exactly.
func (l *localChat) RenderParticipantText(text string, labels map[string]string) string {
	ids := slices.Sorted(maps.Keys(labels))
	return participantLabel.ReplaceAllStringFunc(text, func(match string) string {
		for _, id := range ids {
			if labels[id] == match[1:] {
				if EphemeralLabel(labels[id]) {
					return labels[id]
				}
				return "@" + id
			}
		}
		return match
	})
}

// localListener polls the channel files every 100 ms for the lines that
// ended since it started. Reactions are not events.
type localListener struct {
	area     base.Area
	root     string
	activity func()

	mu     sync.Mutex
	worker *localWorker

	queueMu sync.Mutex
	queue   []ChatEvent
}

// localWorker is one polling goroutine: once stopped, it never queues again
// after the poll it is in.
type localWorker struct {
	stop, done chan struct{}
}

func (w *localWorker) alive() bool {
	select {
	case <-w.done:
		return false
	default:
		return true
	}
}

// localStopGrace is how long Stop waits for a polling goroutine before it
// leaves it behind.
const localStopGrace = 2 * time.Second

func newLocalListener(workspace string, activity func()) *localListener {
	return &localListener{area: base.WorkspaceArea(workspace), root: localChatDir(workspace), activity: activity}
}

// files are the channel files, in name order.
func (l *localListener) files() []string {
	entries, _ := l.area.ReadDir(l.root)
	var files []string
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) == ".jsonl" {
			files = append(files, filepath.Join(l.root, entry.Name()))
		}
	}
	return files
}

func (l *localListener) Terminated() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.worker != nil && !l.worker.alive()
}

func (l *localListener) Connected() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.worker != nil && l.worker.alive()
}

func (l *localListener) AuthFailed() bool { return false }

// Start polls from the files' current ends.
func (l *localListener) Start(context.Context) error {
	l.mu.Lock()
	if l.worker != nil && l.worker.alive() {
		l.mu.Unlock()
		return nil
	}
	offsets := map[string]int{}
	for _, path := range l.files() {
		if info, err := l.area.Stat(path); err == nil {
			offsets[path] = int(info.Size())
		}
	}
	worker := &localWorker{make(chan struct{}), make(chan struct{})}
	l.worker = worker
	l.mu.Unlock()
	go l.poll(worker, offsets)
	l.activity()
	return nil
}

// poll reads each file's complete lines past its offset; a file that shrank
// is read again from its start.
func (l *localListener) poll(worker *localWorker, offsets map[string]int) {
	defer close(worker.done)
	defer guardListener(nil)
	for {
		select {
		case <-worker.stop:
			return
		case <-time.After(100 * time.Millisecond):
		}
		var arrived []ChatEvent
		for _, path := range l.files() {
			data, err := l.area.Read(path)
			if err != nil {
				continue
			}
			offset := offsets[path]
			if offset > len(data) {
				offset = 0
			}
			if last := bytes.LastIndexByte(data[offset:], '\n'); last >= 0 {
				channel := strings.TrimSuffix(filepath.Base(path), ".jsonl")
				for line := range bytes.SplitSeq(data[offset:offset+last], []byte("\n")) {
					if record, err := parseLocalRecord(line); err == nil && !isReaction(record) {
						arrived = append(arrived, localEvent(record, channel))
					}
				}
				offset += last + 1
			}
			offsets[path] = offset
		}
		if len(arrived) > 0 {
			l.queueMu.Lock()
			l.queue = append(l.queue, arrived...)
			l.queueMu.Unlock()
			l.activity()
		}
	}
}

// Stop ends the polling, leaving a goroutine that does not end within the
// grace behind.
func (l *localListener) Stop(context.Context) error {
	l.mu.Lock()
	worker := l.worker
	l.worker = nil
	l.mu.Unlock()
	if worker != nil {
		close(worker.stop)
		select {
		case <-worker.done:
		case <-time.After(localStopGrace):
		}
	}
	return nil
}

func (l *localListener) DrainEvents() []ChatEvent {
	l.queueMu.Lock()
	events := l.queue
	l.queue = nil
	l.queueMu.Unlock()
	return sortedEvents(events)
}

// sortedEvents are events in position order.
func sortedEvents(events []ChatEvent) []ChatEvent {
	slices.SortStableFunc(events, func(a, b ChatEvent) int { return cmp.Compare(a.Position(), b.Position()) })
	return events
}
