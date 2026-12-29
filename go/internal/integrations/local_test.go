package integrations_test

import (
	"encoding/json/jsontext"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/integrations"
)

// localListener is the local listener of a member under root.
func localListener(t *testing.T, root string, activity func()) integrations.EventListener {
	t.Helper()
	listener, err := integrations.NewFactory(integrations.Config{Workspace: root, PersonID: "alice",
		ChatProvider: "local"}, nil).EventListener(activity)
	if err != nil {
		t.Fatal(err)
	}
	return listener
}

func writeChannel(t *testing.T, root, channel string, lines ...string) string {
	t.Helper()
	path := filepath.Join(root, ".guildbotics", "local", "services", "chat", channel+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "")), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func appendLine(t *testing.T, path, line string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(line); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

func ids(events []integrations.ChatEvent) []string {
	var ids []string
	for _, event := range events {
		ids = append(ids, event.MessageID)
	}
	return ids
}

// A missing channel is empty and a missing thread not found, but a channel
// that cannot be read fails; a cursor is a count of ASCII digits; the
// listener reads a line once it ends.
func TestUnreadableChannelsBadCursorsAndPartialLines(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		root := t.TempDir()
		chat := localChat(t, root)
		if _, err := chat.ListThreadEvents(t.Context(), "missing", "root", "", 30); !errors.Is(err, base.ErrServiceNotFound) {
			t.Errorf("missing thread: %v", err)
		}
		if err := os.MkdirAll(filepath.Join(root, ".guildbotics", "local", "services", "chat", "unreadable.jsonl"), 0o755); err != nil {
			t.Fatal(err)
		}
		_, threadErr := chat.ListThreadEvents(t.Context(), "unreadable", "root", "", 30)
		_, channelErr := chat.ListChannelEvents(t.Context(), "unreadable", integrations.ChannelEventsQuery{Limit: 100})
		if !errors.Is(threadErr, base.ErrServiceFailed) || !errors.Is(channelErr, base.ErrServiceFailed) {
			t.Errorf("unreadable channel: %v, %v", threadErr, channelErr)
		}

		listener := localListener(t, root, func() {})
		if err := listener.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		path := writeChannel(t, root, "events", `{"message_id":"good","occurred_at":"2026-01-01T00:00:00Z"}`)
		time.Sleep(180 * time.Millisecond)
		if events := listener.DrainEvents(); len(events) != 0 {
			t.Errorf("a line still being written was read: %v", ids(events))
		}
		appendLine(t, path, "\n")
		time.Sleep(180 * time.Millisecond)
		if events := listener.DrainEvents(); !slices.Equal(ids(events), []string{"good"}) {
			t.Errorf("the ended line gave %v", ids(events))
		}
		if err := listener.Stop(t.Context()); err != nil {
			t.Fatal(err)
		}

		for _, cursor := range []string{"bad", "²", "+5"} {
			_, channelErr := chat.ListChannelEvents(t.Context(), "events", integrations.ChannelEventsQuery{Cursor: cursor, Limit: 100})
			_, threadErr := chat.ListThreadEvents(t.Context(), "events", "good", cursor, 30)
			if !errors.Is(channelErr, base.ErrServiceInvalidContinuation) || !errors.Is(threadErr, base.ErrServiceInvalidContinuation) {
				t.Errorf("cursor %q: %v, %v", cursor, channelErr, threadErr)
			}
		}
	})
}

// A post keeps its status and its mentions, each once, and is listed in a
// window that both starts and ends at its time.
func TestAPostWithStatusIsListedWithItInAnInclusiveWindow(t *testing.T) {
	t.Parallel()
	chat := localChat(t, t.TempDir())
	if _, err := chat.PostMessage(t.Context(), "../outside", "text", "", integrations.ChatPostOptions{}); err == nil {
		t.Fatal("accepted a channel outside chat")
	}
	status, _ := base.WorkflowStatusFromPayload(jsontext.Value(`{"kind":"workflow_error","reason":"failed","person_id":"alice"}`))
	post, err := chat.PostMessage(t.Context(), "window", "@local-alice @local-bob @local-alice", "", integrations.ChatPostOptions{Status: &status})
	if err != nil {
		t.Fatal(err)
	}
	page, err := chat.ListChannelEvents(t.Context(), "window",
		integrations.ChannelEventsQuery{Since: post.OccurredAt, Until: post.OccurredAt, Limit: 100})
	if err != nil || len(page.Events) != 1 {
		t.Fatalf("window: %v, %v", page, err)
	}
	event := page.Events[0]
	if event.Status == nil || string(event.Status.Payload()) != string(status.Payload()) {
		t.Errorf("status %v", event.Status)
	}
	if !slices.Equal(event.Mentions, []string{"local-alice", "local-bob"}) {
		t.Errorf("mentions %v", event.Mentions)
	}
}

// A post never goes before the channel's latest message, even one dated in
// the future: it follows it by a microsecond.
func TestPostsAfterAFutureClockTickStillFollowInOrder(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeChannel(t, root, "clock", `{"message_id":"first","occurred_at":"2099-01-01T00:00:00Z","text":"first"}`+"\n")
	chat := localChat(t, root)
	first, err := chat.PostMessage(t.Context(), "clock", "second", "", integrations.ChatPostOptions{})
	if err != nil {
		t.Fatal(err)
	}
	second, err := chat.PostMessage(t.Context(), "clock", "third", "", integrations.ChatPostOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if gap := second.OccurredAt.Sub(first.OccurredAt); gap != time.Microsecond {
		t.Errorf("the posts are %v apart", gap)
	}
	page, err := chat.ListChannelEvents(t.Context(), "clock", integrations.ChannelEventsQuery{Limit: 100})
	var texts []string
	for _, event := range page.Events {
		texts = append(texts, event.Text)
	}
	if err != nil || !slices.Equal(texts, []string{"first", "second", "third"}) {
		t.Errorf("channel %v, %v", texts, err)
	}
}

// Lines that are not messages are skipped one by one: reads, reactions and
// the listener go on around them, and a status that is no workflow status
// is none.
func TestDamagedLinesLeaveTheChannelThreadReactionAndListenerWorking(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		root := t.TempDir()
		chat := localChat(t, root)
		listener := localListener(t, root, func() {})
		if err := listener.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		message := func(id string) string {
			return `{"message_id":"` + id + `","thread_id":"` + id + `","occurred_at":"2026-10-01T00:00:00Z","text":"` + id + `"}` + "\n"
		}
		lines := []string{message("t1")}
		for _, damaged := range []string{
			"not json",
			"null",
			"[1,2]",
			`{"text":"no id","occurred_at":"2026-10-01T00:00:00+00:00"}`,
			`{"message_id":"x","occurred_at":"yesterday"}`,
			`{"message_id":null,"occurred_at":"2026-10-01T00:00:00+00:00"}`,
			`{"reaction":"ack"}`,
			`{"message_id":"x","occurred_at":"2026-10-01T00:00:00"}`,
		} {
			lines = append(lines, damaged+"\n")
		}
		path := writeChannel(t, root, "c", append(lines, message("t2"))...)

		channel, err := chat.ListChannelEvents(t.Context(), "c", integrations.ChannelEventsQuery{Limit: 100})
		if err != nil || !slices.Equal(ids(channel.Events), []string{"t1", "t2"}) {
			t.Errorf("channel %v, %v", ids(channel.Events), err)
		}
		if thread, err := chat.ListThreadEvents(t.Context(), "c", "t1", "", 30); err != nil || len(thread.Events) != 1 {
			t.Errorf("thread %v, %v", ids(thread.Events), err)
		}
		// The reaction is recorded once, however often it is added.
		for range 2 {
			if err := chat.AddReaction(t.Context(), "c", "t2", base.ReactionAck); err != nil {
				t.Fatal(err)
			}
		}
		data, _ := os.ReadFile(path)
		if got := strings.Count(string(data), `"reaction":"ack"`); got != 2 ||
			!strings.HasSuffix(string(data), `{"message_id":"t2","reaction":"ack","author":"local-alice"}`+"\n") {
			t.Errorf("reactions recorded:\n%s", data)
		}

		time.Sleep(200 * time.Millisecond)
		if events := listener.DrainEvents(); !slices.Equal(ids(events), []string{"t1", "t2"}) || !listener.Connected() {
			t.Errorf("listener gave %v, connected %v", ids(events), listener.Connected())
		}
		if err := listener.Stop(t.Context()); err != nil {
			t.Fatal(err)
		}

		for i, status := range []string{
			`{"kind":"workflow_error","reason":"unknown","person_id":"alice"}`,
			`{"kind":"other","reason":"failed","person_id":"alice"}`,
			`"failed"`,
		} {
			channel := "status" + string(rune('a'+i))
			writeChannel(t, root, channel, `{"message_id":"t1","occurred_at":"2026-10-01T00:00:00Z","status":`+status+"}\n")
			page, err := chat.ListChannelEvents(t.Context(), channel, integrations.ChannelEventsQuery{Limit: 100})
			if err != nil || len(page.Events) != 1 || page.Events[0].Status != nil {
				t.Errorf("status %s: %v, %v", status, page, err)
			}
		}
	})
}

// A stop leaves a stuck poll behind after its grace; a new start polls
// anew, and the stuck poll, once free, never queues or reports again.
func TestABlockedWorkerIsLeftBehindAtTheStopDeadlineAndCannotBeRevived(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		root := t.TempDir()
		path := writeChannel(t, root, "c")
		stuck, release := make(chan struct{}), make(chan struct{})
		var activity atomic.Int64
		var blocking atomic.Bool
		listener := localListener(t, root, func() {
			activity.Add(1)
			if blocking.CompareAndSwap(true, false) {
				close(stuck)
				<-release
			}
		})
		if err := listener.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		blocking.Store(true)
		appendLine(t, path, `{"message_id":"m1","occurred_at":"2026-10-01T00:00:00Z"}`+"\n")
		<-stuck

		stopped := time.Now()
		if err := listener.Stop(t.Context()); err != nil {
			t.Fatal(err)
		}
		if waited := time.Since(stopped); waited != 2*time.Second || listener.Connected() {
			t.Errorf("the stop waited %v, connected %v", waited, listener.Connected())
		}
		if err := listener.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		before := activity.Load()
		close(release)
		time.Sleep(time.Second)
		synctest.Wait()
		if !listener.Connected() || activity.Load() != before {
			t.Errorf("connected %v, activity %d after %d", listener.Connected(), activity.Load(), before)
		}
		if events := listener.DrainEvents(); !slices.Equal(ids(events), []string{"m1"}) {
			t.Errorf("queued %v", ids(events))
		}
		if err := listener.Stop(t.Context()); err != nil {
			t.Fatal(err)
		}
	})
}
