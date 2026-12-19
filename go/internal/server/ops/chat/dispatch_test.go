package chat

import (
	"context"
	"encoding/json/jsontext"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/integrations"
	"guildbotics/go/internal/wire"
)

// thread is a chat service whose thread holds no newer message, and which
// keeps what is posted.
type thread struct {
	integrations.ChatService
	posted []string
}

func (t *thread) ListThreadEvents(context.Context, string, string, string, int) (integrations.ChatEventPage, error) {
	return integrations.ChatEventPage{}, nil
}

func (t *thread) PostMessage(_ context.Context, channel, text, threadID string, _ integrations.ChatPostOptions) (integrations.ChatPostResult, error) {
	t.posted = append(t.posted, text)
	return integrations.ChatPostResult{ChannelID: channel, MessageID: "notice", ThreadID: threadID}, nil
}

// A run no machine is large enough for is explained in its source thread
// at once, and only once however often it is tried again.
func TestRunnerCapacityRefusalIsExplainedOnceInTheSourceThread(t *testing.T) {
	workspace := t.TempDir()
	service := &thread{}
	d := Dispatcher{Store: Store{Writes: base.NewSharedWrites(t.TempDir(), workspace)}, Service: "local", Person: "aiko",
		Client: service, Language: "en", Ready: func(string) bool { return true }}
	at := time.Now().UTC()
	event := integrations.ChatEvent{EventID: "E1", MessageID: "M1", ChannelID: "C1", ThreadID: "T1", AuthorID: "U1", Text: "hello",
		OccurredAt: at}
	if err := d.Store.receive("local", "aiko", event, "social"); err != nil {
		t.Fatal(err)
	}
	refusal := "The member run exceeds the capacity of every eligible machine. It requires 8 vCPU and 8192 MiB of memory.\n\n" +
		"Limits by machine\n- `hub-runner` (4 vCPU, 4096 MiB of memory)"
	batch := &Batch{Invocation: wire.CommandRequestJsonInvocation{RunID: "run",
		Payload: wire.WorkflowInvocationPayload{"context_cursor": jsontext.Value(`""`)},
		Work: &wire.CommandRequestJsonInvocationWork{Chat: &wire.CommandRequestJsonInvocationWorkChat{
			ChannelID: "C1", ThreadID: "T1", EventID: "E1", SelfUserID: "U-self", Service: "local"}}},
		IDs: []string{"E1"}, Limit: 3}
	for attempt := range 2 {
		batch.Attempt = attempt
		if err := d.Complete(t.Context(), batch, nil, nil, Failure{Notice: refusal}, at); err != nil {
			t.Fatal(err)
		}
	}
	if len(service.posted) != 1 || !strings.Contains(service.posted[0], "8 vCPU and 8192 MiB") ||
		!strings.Contains(service.posted[0], "- `hub-runner` (4 vCPU, 4096 MiB of memory)") {
		t.Fatalf("posted %q", service.posted)
	}
}
