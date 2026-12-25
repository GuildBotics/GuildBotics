package chat

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/integrations"
)

// Members subscribed to one local chat share its listener: a live message
// reaches each of them once, a workflow status notice is acknowledged
// without becoming input, and the listener stops with the last of them.
func TestASharedListenerFansOutLiveInputAndKeepsStatusNoticesOut(t *testing.T) {
	r := newRoom(t)
	r.say(line("M0", "M0", "before", 1))
	metadata := map[string]any{"message_channels": []any{map[string]any{"chat": map[string]any{"channel_id": "C1"}}}}
	var connections Connections
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var mu sync.Mutex
	listening := map[string]Reception{}
	var received sync.WaitGroup
	for _, person := range []string{"aiko", "yuki"} {
		factory := integrations.NewFactory(integrations.Config{ChatProvider: "local", PersonID: person, Workspace: r.store.Writes.Workspace}, nil)
		received.Go(func() {
			err := connections.Receive(ctx, r.store, "local", person, metadata, factory, time.Now,
				func(string, string) error { return nil },
				func(health Reception) {
					mu.Lock()
					defer mu.Unlock()
					listening[person] = health
				})
			if err != nil {
				t.Error(err)
			}
		})
	}
	both := func() bool {
		mu.Lock()
		defer mu.Unlock()
		return listening["aiko"].Listener && listening["yuki"].Listener
	}
	deadline := time.Now().Add(5 * time.Second)
	for !both() {
		if time.Now().After(deadline) {
			t.Fatal("the members did not listen")
		}
		time.Sleep(10 * time.Millisecond)
	}
	d, _ := r.member("aiko")
	status, err := base.NewWorkflowStatus(base.WorkflowStatusFields{Reason: base.ReasonFailed, PersonID: "aiko", RunID: "old", Subject: "ticket"})
	if err != nil {
		t.Fatal(err)
	}
	notice, err := d.Client.PostMessage(t.Context(), "C1", "Stopped", "", integrations.ChatPostOptions{Status: &status})
	if err != nil {
		t.Fatal(err)
	}
	r.add(line("M1", "M1", "@local-aiko @local-yuki live", 2))
	for _, person := range []string{"aiko", "yuki"} {
		for {
			cursor, _, err := r.store.ReadQueue("local", person, "C1")
			if err != nil {
				t.Fatal(err)
			}
			ids, _ := r.queue(person)
			if slices.Contains(processed(cursor), "C1:"+notice.MessageID) && slices.Equal(ids, []string{"C1:M1"}) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s received %v, processed %v", person, ids, processed(cursor))
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	cancel()
	received.Wait()
	shared := listening["aiko"].Connection.(*connection)
	if listening["yuki"].Connection != shared || shared.listener.Connected() {
		t.Fatal("the shared listener did not stop with its members")
	}
}
