package api_test

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/integrations/slacktest"
	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/servertest"
	"guildbotics/go/internal/wire"
)

func configureChat(t *testing.T, f *servertest.Fixture, provider string) {
	t.Helper()
	root := filepath.Join(f.Workspace(), ".guildbotics")
	replaceFixtureFile(t, filepath.Join(root, "config/team/project.yml"), "name: Fixture\nlanguage: en\nservices: {chat_service: {name: "+provider+"}}\n")
	replaceFixtureFile(t, filepath.Join(root, "config/team/members", member, "member.yml"),
		"is_active: true\nmessage_channels:\n- name: general\n  chat: {channel_id: C1}\n")
	replaceFixtureFile(t, filepath.Join(root, "local/service.yml"), "scheduled: false\nroutine: false\nevent_queue: true\n")
}

func TestSchedulerReceivesLocalChatAndLabelsUnknownBot(t *testing.T) {
	t.Parallel()
	prompt := make(chan []byte, 1)
	f, _ := runFixture(t, func(_ context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
		select {
		case prompt <- e.Process.Stdin:
		default:
		}
		return wire.CommandReplyJson{}, nil
	})
	configureChat(t, f, "local")
	at := base.FormatRFC3339(time.Now().UTC())
	later := base.FormatRFC3339(time.Now().Add(time.Second).UTC())
	channel := filepath.Join(f.Workspace(), ".guildbotics/local/services/chat/C1.jsonl")
	replaceFixtureFile(t, channel, fmt.Sprintf(`{"message_id":"M1","thread_id":"M1","author":"owner","text":"@local-%s can you look?","occurred_at":%q}
{"message_id":"M2","thread_id":"M1","author":"helper-bot","bot":true,"text":"I can check the logs.","occurred_at":%q}
`, member, at, later))
	start := f.Call(t, "POST", schedulerURL+"/start", map[string]any{})
	if start.Status != 200 {
		t.Fatalf("start %d %s", start.Status, start.Body)
	}
	defer stopScheduler(t, f, true)
	select {
	case raw := <-prompt:
		var request struct {
			Invocation struct {
				Payload struct {
					Prompt struct {
						Messages []struct {
							Author  string `json:"author"`
							Content string `json:"content"`
						} `json:"unprocessed_messages"`
					} `json:"prompt"`
				} `json:"payload"`
			} `json:"invocation"`
		}
		if err := json.Unmarshal(raw, &request); err != nil {
			t.Fatal(err)
		}
		messages := request.Invocation.Payload.Prompt.Messages
		if len(messages) != 2 || messages[0].Author != "user_1" || messages[0].Content != "@"+member+" can you look?" ||
			messages[1].Author != "agent_1" || messages[1].Content != "I can check the logs." {
			t.Fatalf("messages: %+v", messages)
		}
	case <-time.After(12 * time.Second):
		t.Fatal("chat workflow did not start")
	}
}

func TestChatResetFloorsSubscriberAndPreservesCursor(t *testing.T) {
	t.Parallel()
	f, _ := runFixture(t, nil)
	configureChat(t, f, "Slack")
	root := filepath.Join(f.Workspace(), ".guildbotics/state/chat_state/slack", member)
	queue := filepath.Join(root, "pending_events/C1.json")
	cursor := filepath.Join(root, "channels/C1.json")
	thread := filepath.Join(root, "threads/C1/thread.json")
	replaceFixtureFile(t, queue, `{"events":[{"old":"message"}]}`)
	replaceFixtureFile(t, cursor, `{"watermark":"old"}`)
	replaceFixtureFile(t, thread, `{"messages":["keep"]}`)
	r := f.Call(t, "POST", api.Prefix+"/chat/receive-state/reset", nil)
	if r.Status != 200 || r.JSON(t)["members_reset"] != float64(1) || r.JSON(t)["channels_reset"] != float64(1) {
		t.Fatalf("reset %d %s", r.Status, r.Body)
	}
	for _, path := range []string{queue, thread} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("%s survived reset: %v", path, err)
		}
	}
	if string(must(os.ReadFile(cursor))) != `{"watermark":"old"}` {
		t.Fatal("reset changed the cursor")
	}
	var floor struct {
		Cutoff  string `json:"cutoff"`
		Version int    `json:"schema_version"`
	}
	if err := json.Unmarshal(must(os.ReadFile(filepath.Join(root, "receive_cutoff.json"))), &floor); err != nil {
		t.Fatal(err)
	}
	if _, err := time.Parse(time.RFC3339Nano, floor.Cutoff); err != nil || floor.Version != base.SharedRecordSchemaVersion {
		t.Fatalf("cutoff %+v: %v", floor, err)
	}
}

func TestChatReportsUnresolvedSubscriptionWhileRunning(t *testing.T) {
	t.Parallel()
	f, _ := runFixture(t, nil)
	configureChat(t, f, "local")
	replaceFixtureFile(t, filepath.Join(f.Workspace(), ".guildbotics/config/team/members", member, "member.yml"),
		"is_active: true\nmessage_channels:\n- name: design\n  chat: {participation: strict}\n")
	start := f.Call(t, "POST", schedulerURL+"/start", map[string]any{})
	if start.Status != 200 {
		t.Fatalf("start %d %s", start.Status, start.Body)
	}
	defer stopScheduler(t, f, true)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		events := f.Call(t, "GET", schedulerURL+"/status", nil).JSON(t)["events"].(map[string]any)
		people, _ := events["events_missing_channel_persons"].([]any)
		if events["state"] == "running" && len(people) == 1 && people[0] == member {
			reset := f.Call(t, "POST", api.Prefix+"/chat/receive-state/reset", nil)
			if reset.Status != 409 || reset.JSON(t)["code"] != "runtime_running" {
				t.Fatalf("running reset %d %s", reset.Status, reset.Body)
			}
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("unresolved subscription is absent from service state")
}

func TestChatReplyRecordsTeammateHandoff(t *testing.T) {
	t.Parallel()
	result := make(chan error, 1)
	f, _ := runFixture(t, func(ctx context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
		status, ans, err := hostCall(ctx, e, "member", map[string]any{"arguments": []string{"chat", "updates", "--person", member}})
		if reply, _ := ans["result"].(map[string]any); err == nil && (status != 200 || reply["exit_code"] != float64(0)) {
			err = fmt.Errorf("chat updates %d %v", status, ans)
		}
		if err == nil {
			err = hostMember(ctx, e, "@yuki can you help @user_1 with the design?", "chat", "reply", "--channel-id", "C1", "--thread-id", "M1")
		}
		if err == nil {
			err = hostMember(ctx, e, "Done.", "chat", "complete", "--status", "done")
		}
		select {
		case result <- err:
		default:
		}
		return wire.CommandReplyJson{}, err
	})
	configureChat(t, f, "local")
	replaceFixtureFile(t, filepath.Join(f.Root, "identity/.guildbotics/config/team/members/yuki/identity.yml"),
		"person_id: yuki\nname: Yuki\nperson_type: agent\nprofile: {}\n")
	replaceFixtureFile(t, filepath.Join(f.Workspace(), ".guildbotics/config/team/members/yuki/member.yml"), "is_active: false\n")
	channel := filepath.Join(f.Workspace(), ".guildbotics/local/services/chat/C1.jsonl")
	at := base.FormatRFC3339(time.Now().UTC())
	replaceFixtureFile(t, channel, fmt.Sprintf(`{"message_id":"M1","thread_id":"M1","author":"owner","text":"@local-%s can you look?","occurred_at":%q}`+"\n", member, at))
	start := f.Call(t, "POST", schedulerURL+"/start", map[string]any{})
	if start.Status != 200 {
		t.Fatalf("start %d %s", start.Status, start.Body)
	}
	defer stopScheduler(t, f, true)
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(12 * time.Second):
		t.Fatal("chat workflow did not finish")
	}
	path := filepath.Join(f.Workspace(), ".guildbotics/state/chat_state/local", member, "threads/C1/M1.json")
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var state struct {
			Handoffs []struct {
				Person  string `json:"person_id"`
				Message string `json:"message_id"`
				Text    string `json:"text"`
			} `json:"handoffs"`
		}
		if err := json.Unmarshal(raw, &state); err != nil {
			t.Fatal(err)
		}
		if len(state.Handoffs) > 0 {
			handoff := state.Handoffs[0]
			lines := strings.Split(strings.TrimSpace(string(must(os.ReadFile(channel)))), "\n")
			var reply map[string]any
			if len(lines) != 2 {
				t.Fatal(lines)
			}
			if err := json.Unmarshal([]byte(lines[1]), &reply); err != nil {
				t.Fatal(err)
			}
			const want = "@local-yuki can you help user_1 with the design?"
			if reply["text"] != want {
				t.Fatalf("reply text %q", reply["text"])
			}
			if handoff.Person != "yuki" || handoff.Message != reply["message_id"] || handoff.Text != want {
				t.Fatalf("handoff %+v", handoff)
			}
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("thread is missing a recorded handoff")
}

func TestLocalChatRetainsLiveInputWhileSharedWritesAreBusy(t *testing.T) {
	t.Parallel()
	entered := make(chan struct{}, 1)
	f, _ := runFixture(t, func(context.Context, environment.Entry) (wire.CommandReplyJson, error) {
		select {
		case entered <- struct{}{}:
		default:
		}
		return wire.CommandReplyJson{}, nil
	})
	configureChat(t, f, "local")
	channel := filepath.Join(f.Workspace(), ".guildbotics/local/services/chat/C1.jsonl")
	replaceFixtureFile(t, channel, "")
	r := f.Call(t, "POST", schedulerURL+"/start", map[string]any{})
	if r.Status != 200 {
		t.Fatalf("start %d %s", r.Status, r.Body)
	}
	defer stopScheduler(t, f, true)
	floor := time.Now().Add(5 * time.Second)
	for {
		state := f.Call(t, "GET", schedulerURL+"/status", nil).JSON(t)["events"].(map[string]any)
		if state["listener_count"] == float64(1) {
			break
		}
		if time.Now().After(floor) {
			t.Fatal("listener did not start")
		}
		time.Sleep(5 * time.Millisecond)
	}
	lock := must(base.AcquireIdentityLock(filepath.Join(f.Root, "identity"), time.Second))
	defer func() {
		if lock != nil {
			lock.Release()
		}
	}()
	at := base.FormatRFC3339(time.Now().UTC())
	replaceFixtureFile(t, channel, fmt.Sprintf(`{"message_id":"M1","thread_id":"M1","author":"owner","text":"@local-%s can you look?","occurred_at":%q}`+"\n", member, at))
	floor = time.Now().Add(5 * time.Second)
	for {
		state := f.Call(t, "GET", schedulerURL+"/status", nil).JSON(t)["events"].(map[string]any)
		if state["events_drained_count"] == float64(1) {
			break
		}
		if time.Now().After(floor) {
			t.Fatal("listener did not read the event")
		}
		time.Sleep(5 * time.Millisecond)
	}
	lock.Release()
	lock = nil
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("receiver lost input during contention")
	}
}

func TestSlackChatRetriesOpeningAndAcknowledgesBinaryFrame(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		slack := slacktest.New(t)
		slack.Reply("apps.connections.open", http.StatusServiceUnavailable, nil)
		slack.Reply("apps.connections.open", http.StatusOK, map[string]any{"ok": true})
		slack.Reply("conversations.list", http.StatusServiceUnavailable, nil)
		slack.Queue(slacktest.Socket{Binary: true, Frames: []string{
			`{"type":"events_api","envelope_id":"E1","payload":{"event":{"type":"message","channel":"C0OTHER","user":"U0OWNER","text":"hello","ts":"1800000000.000100"}}}`,
		}})
		f := servertest.New(t, servertest.Options{ChatTransport: slack.Transport})
		configureChat(t, f, "slack")
		identity := filepath.Join(f.Root, "identity")
		replaceFixtureFile(t, filepath.Join(identity, ".guildbotics/config/team/members", member, "identity.yml"),
			"person_id: "+member+"\nname: Fixture Member\nperson_type: agent\nprofile: {}\n")
		replaceFixtureFile(t, filepath.Join(f.Workspace(), ".guildbotics/config/team/project.yml"),
			"name: Fixture\nlanguage: en\nservices: {chat_service: {name: slack, base_url: "+slacktest.Base+"}}\n")
		replaceFixtureFile(t, filepath.Join(f.Workspace(), ".guildbotics/config/team/members", member, "member.yml"),
			"is_active: true\nmessage_channels:\n- name: general\n  chat: {channel_id: C0GENERAL}\n- name: design\n  chat: {enabled: true}\n")
		secrets := must(config.NewSecretStore(base.NewSharedWrites(identity, f.Workspace()), config.IdentityScope,
			config.DeviceKey{MachineRoot: filepath.Dir(f.Data()), Keychain: f.Keys}))
		if err := secrets.SetMany(map[string]string{
			config.PersonSecretName(member, "SLACK_APP_TOKEN"): "synthetic-app",
			config.PersonSecretName(member, "SLACK_BOT_TOKEN"): "synthetic-bot",
		}); err != nil {
			t.Fatal(err)
		}
		start := f.Call(t, "POST", schedulerURL+"/start", map[string]any{})
		if start.Status != 200 {
			t.Fatalf("start %d %s", start.Status, start.Body)
		}
		defer stopScheduler(t, f, false)
		for i := 0; i < 100; i++ {
			synctest.Wait()
			events := f.Call(t, "GET", schedulerURL+"/status", nil).JSON(t)["events"].(map[string]any)
			if slices.Equal(slack.Acks(), []string{"E1"}) && events["events_drained_count"] == float64(1) {
				people, _ := events["events_missing_channel_persons"].([]any)
				if events["events_auth_failed_count"] != float64(0) || events["events_error_count"] != float64(1) ||
					len(people) != 1 || people[0] != member {
					t.Fatal(events)
				}
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("unacknowledged socket frames: %v", slack.Acks())
	})
}
