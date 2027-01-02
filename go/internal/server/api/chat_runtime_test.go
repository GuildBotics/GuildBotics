package api_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/envtest"
	"guildbotics/go/internal/integrations/slacktest"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/ops/chat"
	memberops "guildbotics/go/internal/server/ops/member"
	"guildbotics/go/internal/server/servertest"
	"guildbotics/go/internal/wire"
)

// chatMessage is a line of a local chat channel: a message of thread the
// owner wrote now.
func chatMessage(id, thread, text string) string {
	return fmt.Sprintf(`{"message_id":%q,"thread_id":%q,"author":"local-owner","text":%q,"occurred_at":%q}`+"\n",
		id, thread, text, base.FormatRFC3339(time.Now().UTC()))
}

// chatChannel is the local chat channel C1 of f.
func chatChannel(f *servertest.Fixture) string {
	return filepath.Join(f.Workspace(), ".guildbotics/local/services/chat/C1.jsonl")
}

// chatLines are the messages of channel, oldest first.
func chatLines(t *testing.T, channel string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for line := range strings.Lines(string(must(os.ReadFile(channel)))) {
		var row map[string]any
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, row)
	}
	return lines
}

func appendChat(t *testing.T, channel, lines string) {
	t.Helper()
	file := must(os.OpenFile(channel, os.O_APPEND|os.O_WRONLY, 0))
	defer file.Close()
	if _, err := file.WriteString(lines); err != nil {
		t.Fatal(err)
	}
}

// chatQueue is the member's input of C1 still to handle, and the path it
// is kept at.
func chatQueue(t *testing.T, f *servertest.Fixture) ([]map[string]any, string) {
	t.Helper()
	path := filepath.Join(f.Workspace(), ".guildbotics/state/chat_state/local", member, "pending_events/C1.json")
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, path
	}
	var queue struct {
		Events []map[string]any `json:"events"`
	}
	if err != nil || json.Unmarshal(data, &queue) != nil {
		t.Fatalf("queue %s: %v", data, err)
	}
	return queue.Events, path
}

// eventually waits for done, which the running service makes true.
func eventually(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatal(what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// chatTurn is what a chat run's guest is given.
type chatTurn struct {
	Invocation struct {
		RunID   string `json:"run_id"`
		Payload struct {
			// MessageID is the message a reaction of the run goes to.
			MessageID     string `json:"message_id"`
			ContextCursor string `json:"context_cursor"`
			Effort        string `json:"effort"`
			Prompt        struct {
				EventIDs []string       `json:"event_ids"`
				Messages []toldMessage  `json:"unprocessed_messages"`
				Context  []toldMessage  `json:"thread_context"`
				Previous map[string]any `json:"previous_thread_context"`
			} `json:"prompt"`
		} `json:"payload"`
		Work struct {
			Identity string           `json:"identity"`
			Chat     wire.ChatSubject `json:"chat"`
		} `json:"work"`
	} `json:"invocation"`
}

// toldMessage is a message as a chat run's guest is told it.
type toldMessage struct {
	Author  string `json:"author"`
	Content string `json:"content"`
}

func turnOf(e environment.Entry) (chatTurn, error) {
	var turn chatTurn
	err := json.Unmarshal(e.Process.Stdin, &turn)
	return turn, err
}

// answering is a member that replies text in the thread it is asked in,
// keeping each turn it is given.
type answering struct {
	text  string
	mu    sync.Mutex
	turns []chatTurn
}

func (a *answering) guest(ctx context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
	turn, err := turnOf(e)
	if err != nil {
		return wire.CommandReplyJson{}, err
	}
	a.mu.Lock()
	a.turns = append(a.turns, turn)
	a.mu.Unlock()
	subject := turn.Invocation.Work.Chat
	status, ans, err := hostCall(ctx, e, "member", map[string]any{"arguments": []string{"chat", "updates", "--person", member}})
	if reply, _ := ans["result"].(map[string]any); err == nil && (status != 200 || reply["exit_code"] != float64(0)) {
		err = fmt.Errorf("chat updates %d %v", status, ans)
	}
	if err == nil {
		err = hostMember(ctx, e, a.text, "chat", "reply", "--channel-id", subject.ChannelID, "--thread-id", subject.ThreadID)
	}
	if err == nil {
		err = hostMember(ctx, e, "Done.", "chat", "complete", "--status", "done")
	}
	return wire.CommandReplyJson{}, err
}

func (a *answering) given() []chatTurn {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.turns)
}

// replies are the lines of channel that say text.
func replies(t *testing.T, channel, text string) []map[string]any {
	t.Helper()
	return slices.DeleteFunc(chatLines(t, channel), func(line map[string]any) bool { return line["text"] != text })
}

// A mention in a subscribed channel gets the member's reply in its thread,
// and the reception tells its start and end under the service's run.
func TestAMentionInASubscribedChannelGetsTheMembersReplyInItsThread(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		asked := &answering{text: "On it."}
		f, _ := runFixture(t, asked.guest)
		configureChat(t, f, "local")
		channel := chatChannel(f)
		replaceFixtureFile(t, channel, chatMessage("M1", "M1", "@local-"+member+" can you look?"))
		f.RunService(t)
		eventually(t, "the member did not reply", func() bool { return len(replies(t, channel, "On it.")) == 1 })
		if reply := replies(t, channel, "On it.")[0]; reply["thread_id"] != "M1" {
			t.Fatalf("reply %v", reply)
		}
		answer := stopScheduler(t, f, false)
		var types []string
		var stopped any
		runs := map[any]bool{}
		sessions := must(filepath.Glob(filepath.Join(f.Workspace(), ".guildbotics/local/run/sessions/system-*.jsonl")))
		for _, path := range sessions {
			for line := range strings.Lines(string(must(os.ReadFile(path)))) {
				var event map[string]any
				if err := json.Unmarshal([]byte(line), &event); err != nil {
					t.Fatal(err)
				}
				kind, _ := event["type"].(string)
				attributes, _ := event["attributes"].(map[string]any)
				if strings.HasPrefix(kind, "events.") || strings.HasPrefix(kind, "scheduler.") {
					runs[attributes["service_run_id"]] = true
				}
				if strings.HasPrefix(kind, "events.") {
					types = append(types, kind)
				}
				if kind == "events.stopped" {
					stopped = event["payload"]
				}
			}
		}
		want := []string{"events.starting", "events.running", "events.stopping", "events.stopped"}
		if !slices.Equal(types, want) || len(runs) != 1 {
			t.Fatalf("reception %v under %v", types, runs)
		}
		// The stop is told as its answer tells it.
		if !reflect.DeepEqual(stopped, answer["events"]) {
			t.Fatalf("stopped %v, answer %v", stopped, answer["events"])
		}
		// The run's record names its thread and the service run it was part of.
		record := must(observability.OpenRunStore(f.Workspace()).Read(asked.given()[0].Invocation.RunID))
		if record.Attributes["chat.provider"] != "local" || record.Attributes["chat.thread"] != "M1" || record.Attributes["event_id"] != "C1:M1" ||
			!runs[record.Attributes["service_run_id"]] {
			t.Fatalf("record attributes %v", record.Attributes)
		}
	})
}

// A chat run is told who wrote and who is mentioned by name, in what it is
// given and in every later reading of the chat; the accounts of the team stay
// on the Hub. Whoever is not of the team stays told apart.
func TestAChatRunIsToldPeopleByNameAndNeverTheAccountsOfTheTeam(t *testing.T) {
	t.Parallel()
	var channel string
	var f *servertest.Fixture
	// What the run read, by where it read it.
	read := map[string]string{}
	var turn chatTurn
	done := make(chan error, 1)
	work := func(ctx context.Context, e environment.Entry) error {
		read["input"] = string(e.Process.Stdin)
		var err error
		if turn, err = turnOf(e); err != nil {
			return err
		}
		ask := func(name string, args ...string) (map[string]any, error) {
			status, answer, err := hostCall(ctx, e, "member", map[string]any{"arguments": append(args, "--person", member, "--format", "json")})
			result, _ := answer["result"].(map[string]any)
			out, _ := result["stdout"].(string)
			read[name] = out
			var told map[string]any
			if err == nil && (status != 200 || json.Unmarshal([]byte(out), &told) != nil) {
				err = fmt.Errorf("%s %d %v", name, status, answer)
			}
			return told, err
		}
		appendChat(t, channel, chatMessage("M3", "M1", "@local-yuki takes over")+
			strings.ReplaceAll(chatMessage("M4", "M1", "stop it"), "local-owner", "visitor")+
			strings.ReplaceAll(chatMessage("M5", "M1", "me too"), "local-owner", "newcomer"))
		eventually(t, "the later posts were not received", func() bool {
			queue, _ := chatQueue(t, f)
			return slices.ContainsFunc(queue, func(row map[string]any) bool { return row["event_id"] == "C1:M5" })
		})
		if told, err := ask("updates", "chat", "updates"); err != nil || told["status"] != "new_messages" {
			return fmt.Errorf("updates %v: %w", told, err)
		}
		if _, err := ask("thread", "chat", "inspect", "thread", "--channel-id", "C1", "--thread-id", "M1"); err != nil {
			return err
		}
		if _, err := ask("context", "context"); err != nil {
			return err
		}
		if err := hostMember(ctx, e, "@yuki please. @user_1", "chat", "reply", "--channel-id", "C1", "--thread-id", "M1"); err != nil {
			return err
		}
		_, answer, err := hostCall(ctx, e, "evidence", map[string]any{})
		if err != nil {
			return err
		}
		read["evidence"] = string(must(json.Marshal(answer)))
		return hostMember(ctx, e, "Done.", "chat", "complete", "--status", "done")
	}
	f, _ = runFixture(t, func(ctx context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
		err := work(ctx, e)
		select {
		case done <- err:
		default:
		}
		return wire.CommandReplyJson{}, err
	})
	configureChat(t, f, "local")
	addAgent(t, f, "yuki", "Yuki", true)
	addAgent(t, f, "ken", "Ken", true)
	channel = chatChannel(f)
	replaceFixtureFile(t, channel, strings.ReplaceAll(chatMessage("M1", "M1", "The design is stuck."), "local-owner", "visitor")+
		chatMessage("M2", "M1", "@local-"+member+" ask @local-yuki"))
	f.RunService(t)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	eventually(t, "the reply was not posted", func() bool { return len(replies(t, channel, "@local-yuki please. user_1")) == 1 })
	stopScheduler(t, f, false)

	for where, text := range read {
		// Ken neither wrote nor was mentioned; Yuki is told by name only.
		for _, account := range []string{"local-ken", "local-yuki", "local-owner"} {
			if strings.Contains(text, account) {
				t.Errorf("%s tells the account %s", where, account)
			}
		}
	}
	if got := turn.Invocation.Payload.Prompt.Messages; len(got) != 2 || got[0].Author != "user_1" || got[1].Author != "owner" || got[1].Content != "@"+member+" ask @yuki" {
		t.Errorf("messages %+v", got)
	}
	type message struct {
		Author string `json:"author"`
		Text   string `json:"text"`
	}
	rows := func(where string) []message {
		var told struct {
			Messages []message `json:"messages"`
		}
		if err := json.Unmarshal([]byte(read[where]), &told); err != nil {
			t.Fatal(err)
		}
		return told.Messages
	}
	// Nobody has named the newcomer, who joined after the run was given its input.
	later := []message{{"owner", "@yuki takes over"}, {"user_1", "stop it"}, {"", "me too"}}
	if got := rows("updates"); !slices.Equal(got, later) {
		t.Errorf("updates %+v", got)
	}
	if got := rows("thread"); !slices.Equal(got, append([]message{{"user_1", "The design is stuck."}, {"owner", "@" + member + " ask @yuki"}}, later...)) {
		t.Errorf("thread %+v", got)
	}
	// The guest proves with these that the thread is still the one it was given.
	var given struct {
		Invocation struct {
			Payload struct {
				Prompt struct {
					Snapshot []any `json:"source_snapshot"`
				} `json:"prompt"`
			} `json:"payload"`
		} `json:"invocation"`
	}
	var thread struct {
		Messages []any `json:"messages"`
	}
	if json.Unmarshal([]byte(read["input"]), &given) != nil || json.Unmarshal([]byte(read["thread"]), &thread) != nil ||
		!reflect.DeepEqual(given.Invocation.Payload.Prompt.Snapshot, thread.Messages[:2]) {
		t.Errorf("snapshot %v, thread %v", given, thread)
	}
	if !strings.Contains(read["context"], `"@yuki"`) {
		t.Errorf("no mention of Yuki in %s", read["context"])
	}
}

// A member answers, in the thread it started too, what its participation lets
// it: what addresses it in any case, a later message of its own thread unless
// it is muted, and whatever addresses nobody else when it is social. The rest
// is settled without a run.
func TestEachMemberAnswersWhatItsParticipationLetsIt(t *testing.T) {
	t.Parallel()
	turns := make(chan chatTurn, 20)
	release := make(chan struct{})
	close(release)
	f, _ := runFixture(t, sharedChatGuest(turns, release))
	configureChat(t, f, "local")
	for person, chat := range map[string]string{"friend": "channel_id: C2, participation: social", "quiet": "channel_id: C1, participation: muted"} {
		addAgent(t, f, person, person, true)
		replaceFixtureFile(t, configPath(f, "team/members/"+person+"/member.yml"),
			"is_active: true\nmessage_channels:\n- name: general\n  chat: {"+chat+"}\n")
	}
	by := func(author, line string) string { return strings.Replace(line, "local-owner", "local-"+author, 1) }
	channel := chatChannel(f)
	replaceFixtureFile(t, channel, by(member, chatMessage("M1", "M1", "report"))+by("quiet", chatMessage("M2", "M1", "thanks"))+
		chatMessage("M3", "M1", "what changed?")+
		by("quiet", chatMessage("N1", "N1", "note"))+chatMessage("N2", "N1", "what is it?")+
		chatMessage("O1", "O1", "@local-quiet can you look?"))
	replaceFixtureFile(t, filepath.Join(filepath.Dir(channel), "C2.jsonl"),
		chatMessage("P1", "P1", "lunch?")+chatMessage("Q1", "Q1", "@local-quiet can you look?"))
	f.RunService(t)
	store := chat.Store{Writes: base.NewSharedWrites(filepath.Join(f.Root, "identity"), f.Workspace())}
	first := []string{"C1:M1", "C1:M2", "C1:M3", "C1:N1", "C1:N2", "C1:O1"}
	for person, ids := range map[string][]string{member: first, "quiet": first, "friend": {"C2:P1", "C2:Q1"}} {
		eventually(t, "input of "+person+" was left", func() bool {
			cursor, _, err := store.ReadQueue("local", person, ids[0][:2])
			if err != nil {
				t.Fatal(err)
			}
			processed, _ := cursor["processed_event_ids"].([]any)
			return !slices.ContainsFunc(ids, func(id string) bool { return !slices.Contains(processed, any(id)) })
		})
	}
	stopScheduler(t, f, false)
	close(turns)
	var answered []string
	for turn := range turns {
		subject := turn.Invocation.Work.Chat
		answered = append(answered, strings.TrimPrefix(subject.SelfUserID, "local-")+" "+subject.ThreadID)
	}
	slices.Sort(answered)
	if want := []string{member + " M1", "friend P1", "quiet O1"}; !slices.Equal(answered, want) {
		t.Fatalf("answered %v, want %v", answered, want)
	}
}

// A message that does not address the member is settled without a run,
// while the member answers the one that does.
func TestAMessageNotAddressedToTheMemberGetsNoRun(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		asked := &answering{text: "On it."}
		f, _ := runFixture(t, asked.guest)
		configureChat(t, f, "local")
		channel := chatChannel(f)
		replaceFixtureFile(t, channel, chatMessage("M0", "M0", "lunch, anyone?")+chatMessage("M1", "M1", "@local-"+member+" can you look?"))
		f.RunService(t)
		eventually(t, "the member did not answer", func() bool { return len(replies(t, channel, "On it.")) == 1 })
		eventually(t, "input was left", func() bool { queue, _ := chatQueue(t, f); return len(queue) == 0 })
		stopScheduler(t, f, false)
		runs := must(observability.OpenRunStore(f.Workspace()).Records())
		if turns := asked.given(); len(runs) != 1 || len(turns) != 1 || turns[0].Invocation.Work.Chat.ThreadID != "M1" {
			t.Fatalf("runs %v, turns %v", runs, turns)
		}
	})
}

// rateLimited is the reply of a run whose AI CLI tool is limited until reset.
func rateLimited(reset string) wire.CommandReplyJson {
	details := wire.CommandReplyJsonFailureCliAgentResult{
		"error_category": jsontext.Value(`"rate_limited"`),
		"error_details":  jsontext.Value(`{"retry_after_at":"` + reset + `","retry_after_text":"in a while"}`),
	}
	return wire.CommandReplyJson{Failure: &wire.CommandReplyJsonFailure{Type: "CliAgentExecutionError", Message: "limited", CliAgentResult: &details}}
}

// A chat run that ends rate limited tells its thread at once, and its
// input waits until the limit resets. The notice is received without becoming
// input itself.
func TestARateLimitedChatRunTellsTheThreadAndWaitsForTheReset(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const reset = "2099-01-01T00:00:00+00:00"
		f, _ := runFixture(t, func(ctx context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
			facts, err := envtest.Facts(e)
			if err != nil {
				return wire.CommandReplyJson{}, err
			}
			key := map[string]string{"person_id": facts.PersonID, "work_kind": facts.WorkKind, "work_identity": facts.WorkIdentity, "adapter": "codex"}
			if code, _, err := hostCall(ctx, e, "resolve", map[string]any{"key": key, "policy": "auto", "model": ""}); err != nil || code != 200 {
				return wire.CommandReplyJson{}, fmt.Errorf("resolve: %d %v", code, err)
			}
			return rateLimited(reset), nil
		})
		configureChat(t, f, "local")
		channel := chatChannel(f)
		replaceFixtureFile(t, channel, chatMessage("M1", "M1", "@local-"+member+" can you look?"))
		f.RunService(t)
		eventually(t, "the thread was not told", func() bool { return len(chatLines(t, channel)) == 2 })
		notice := chatLines(t, channel)[1]
		if status, _ := notice["status"].(map[string]any); notice["thread_id"] != "M1" || status["reason"] != "rate_limited" {
			t.Fatalf("notice %v", notice)
		}
		eventually(t, "the input does not wait for the reset", func() bool {
			queue, _ := chatQueue(t, f)
			return len(queue) == 1 && queue[0]["next_attempt_at"] == reset
		})
		store := chat.Store{Writes: base.NewSharedWrites(filepath.Join(f.Root, "identity"), f.Workspace())}
		eventually(t, "the notice was not received", func() bool {
			cursor, _, err := store.ReadQueue("local", member, "C1")
			if err != nil {
				t.Fatal(err)
			}
			received, _ := cursor["processed_event_ids"].([]any)
			return slices.Contains(received, any(fmt.Sprint("C1:", notice["message_id"])))
		})
		stopScheduler(t, f, false)
		queue, _ := chatQueue(t, f)
		chatTrace(t, f, queue[0], "rate_limited")
		status := f.Call(t, "GET", api.Prefix+"/members/status", nil)
		if got := diagnosticFields(t, diagnosticFields(t, status.JSON(t)["rate_limits"])[member]); got["retry_after_at"] != reset {
			t.Fatal(got)
		}
	})
}

// chatTrace checks that the trace of the run of queued, thread M1's head,
// names its thread and says what became of it.
func chatTrace(t *testing.T, f *servertest.Fixture, queued map[string]any, want string) {
	t.Helper()
	detail := f.Call(t, "GET", api.Prefix+"/diagnostics/traces/"+fmt.Sprint(queued["run_id"]), nil)
	var body struct {
		Summary struct {
			Status     string            `json:"status"`
			Attributes map[string]string `json:"attributes"`
		} `json:"summary"`
	}
	if detail.Status != 200 || json.Unmarshal(detail.Body, &body) != nil || body.Summary.Status != want ||
		body.Summary.Attributes["chat.thread"] != "M1" || body.Summary.Attributes["event_id"] != "C1:M1" {
		t.Fatalf("trace %d %s", detail.Status, detail.Body)
	}
}

// A failed run is tried again at once when someone of the team writes in its
// thread, once; nobody else hastens it, nor anyone a run that waits for its
// limit to reset.
func TestALaterMessageOfTheTeamHastensAFailedRunOnce(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, author string
		reset        time.Duration
		waits        []time.Duration
	}{
		{"the team", "local-owner", 0, []time.Duration{0, 2 * time.Minute}},
		{"an outsider", "visitor", 0, []time.Duration{time.Minute, 2 * time.Minute}},
		{"a rate limit", "local-owner", 3 * time.Minute, []time.Duration{3 * time.Minute}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var mu sync.Mutex
				var at []time.Time
				var turns []chatTurn
				f, _ := runFixture(t, func(_ context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
					turn, err := turnOf(e)
					mu.Lock()
					at, turns = append(at, time.Now()), append(turns, turn)
					mu.Unlock()
					if err != nil || c.reset == 0 {
						return wire.CommandReplyJson{}, errors.Join(err, errors.New("fixture failure"))
					}
					return rateLimited(base.FormatRFC3339(time.Now().Add(c.reset).UTC())), nil
				})
				configureChat(t, f, "local")
				channel := chatChannel(f)
				replaceFixtureFile(t, channel, chatMessage("M1", "M1", "@local-"+member+" can you look?"))
				f.RunService(t)
				eventually(t, "no retry was scheduled", func() bool {
					queue, _ := chatQueue(t, f)
					return len(queue) == 1 && queue[0]["next_attempt_at"] != nil
				})
				appendChat(t, channel, strings.Replace(chatMessage("M2", "M1", "please"), "local-owner", c.author, 1))
				time.Sleep(4 * time.Minute)
				stopScheduler(t, f, false)
				var waits []time.Duration
				for i := 1; i < len(at); i++ {
					waits = append(waits, at[i].Sub(at[i-1]).Round(time.Minute/2))
				}
				if !slices.Equal(waits, c.waits) {
					t.Fatalf("waited %v, want %v", waits, c.waits)
				}
				if retry := turns[1].Invocation; retry.RunID != turns[0].Invocation.RunID || !slices.Contains(retry.Payload.Prompt.EventIDs, "C1:M2") {
					t.Fatalf("retry %+v", retry)
				}
			})
		})
	}
}

// A failed chat run is tried again later without a word in the thread,
// until its last attempt fails: then the thread hears it was given up, and
// what was written after the message that started it gets its own turn.
func TestAFailedChatRunIsRetriedQuietlyUntilItsLastAttempt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f, _ := runFixture(t, func(context.Context, environment.Entry) (wire.CommandReplyJson, error) {
			return wire.CommandReplyJson{}, errors.New("fixture failure")
		})
		configureChat(t, f, "local")
		channel := chatChannel(f)
		replaceFixtureFile(t, channel, chatMessage("M1", "M1", "@local-"+member+" can you look?")+chatMessage("M2", "M1", "and this"))
		f.RunService(t)
		eventually(t, "no retry was scheduled", func() bool {
			queue, _ := chatQueue(t, f)
			return len(queue) == 2 && queue[0]["next_attempt_at"] != nil
		})
		queue, path := chatQueue(t, f)
		retry := queue[0]
		due, err := time.Parse(time.RFC3339Nano, fmt.Sprint(retry["next_attempt_at"]))
		if err != nil || retry["last_error_category"] != "failed" || retry["attempt_count"] != float64(1) || !due.After(time.Now()) ||
			len(chatLines(t, channel)) != 2 {
			t.Fatalf("retry %v: %v", retry, err)
		}
		chatTrace(t, f, retry, "retry_scheduled")
		// Its next attempt, due now, is its last.
		retry["attempt_count"] = retry["max_attempts"].(float64) - 1
		retry["next_attempt_at"] = base.FormatRFC3339(time.Now().UTC())
		if err := base.NewSharedWrites(filepath.Join(f.Root, "identity"), f.Workspace()).Transaction(func(w *base.Writer) error {
			return w.WriteJSON(path, map[string]any{"schema_version": base.SharedRecordSchemaVersion, "events": queue})
		}); err != nil {
			t.Fatal(err)
		}
		eventually(t, "the thread was not told", func() bool { return len(chatLines(t, channel)) == 3 })
		notice := chatLines(t, channel)[2]
		if status, _ := notice["status"].(map[string]any); notice["thread_id"] != "M1" || status["reason"] != "failed" {
			t.Fatalf("notice %v", notice)
		}
		eventually(t, "the later message got no turn of its own", func() bool {
			queue, _ := chatQueue(t, f)
			return len(queue) == 1 && queue[0]["event_id"] == "C1:M2" && queue[0]["attempt_count"] == float64(1) && queue[0]["run_id"] != retry["run_id"]
		})
		stopScheduler(t, f, false)
		chatTrace(t, f, retry, "abandoned")
	})
}

// A reply posted in the member's thread while the service is stopped
// reaches the member when the service starts again, as the same work: with what
// was said before, the thread's recorded focus and effort, and the message to
// react to, the latest one not the member's own.
func TestAReplyPostedWhileStoppedReachesTheMemberWhenItStartsAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		asked := &answering{text: "On it."}
		f, _ := runFixture(t, asked.guest)
		configureChat(t, f, "local")
		channel := chatChannel(f)
		replaceFixtureFile(t, channel, chatMessage("M1", "M1", "@local-"+member+" can you look?"))
		f.RunService(t)
		eventually(t, "the member did not reply", func() bool { return len(replies(t, channel, "On it.")) == 1 })
		stopScheduler(t, f, false)
		replaceFixtureFile(t, filepath.Join(f.Workspace(), ".guildbotics/state/chat_state/local", member, "threads/C1/M1.json"),
			`{"thread_topic":"release","latest_focus":"review","effort":"high"}`)
		appendChat(t, channel, chatMessage("M3", "M1", "one more thing?")+
			strings.Replace(chatMessage("M4", "M1", "already finished"), "local-owner", "local-"+member, 1))
		if started := f.Call(t, "POST", schedulerURL+"/start", map[string]any{}); started.Status != 200 {
			t.Fatalf("restart %d %s", started.Status, started.Body)
		}
		eventually(t, "the member did not answer the later reply", func() bool { return len(replies(t, channel, "On it.")) == 2 })
		stopScheduler(t, f, false)
		first, later := asked.given()[0].Invocation, asked.given()[1].Invocation
		given := later.Payload
		if later.Work.Identity != first.Work.Identity || given.MessageID != "M3" || !strings.HasSuffix(given.ContextCursor, "M4") || given.Effort != "high" ||
			!reflect.DeepEqual(given.Prompt.Previous, map[string]any{"thread_topic": "release", "latest_focus": "review"}) ||
			!slices.Equal(given.Prompt.Context, []toldMessage{{"owner", "@" + member + " can you look?"}, {member, "On it."}}) ||
			!slices.Equal(given.Prompt.Messages, []toldMessage{{"owner", "one more thing?"}, {member, "already finished"}}) {
			t.Fatalf("first %+v, later %+v", first, later)
		}
	})
}

// A service that starts catches up on the last hour, or on what was written
// since its reception was reset, however long the thread is. A thread it
// followed that is gone holds up no other.
func TestTheServiceCatchesUpOnItsWindowAndGivesUpAThreadThatIsGone(t *testing.T) {
	t.Parallel()
	for _, reset := range []bool{false, true} {
		t.Run(fmt.Sprintf("reset=%t", reset), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				asked := &answering{text: "On it."}
				f, _ := runFixture(t, asked.guest)
				configureChat(t, f, "local")
				channel := chatChannel(f)
				var older strings.Builder
				older.WriteString(chatMessage("M1", "M1", "report"))
				for i := range 100 {
					older.WriteString(chatMessage(fmt.Sprintf("older-%d", i), "M1", "@local-"+member+" older"))
				}
				older.WriteString(chatMessage("N1", "N1", "older"))
				replaceFixtureFile(t, channel, older.String())
				if reset {
					time.Sleep(time.Minute)
					if response := f.Call(t, "POST", api.Prefix+"/chat/receive-state/reset", nil); response.Status != 200 {
						t.Fatalf("reset %d %s", response.Status, response.Body)
					}
				} else {
					time.Sleep(2 * time.Hour)
				}
				time.Sleep(time.Minute)
				appendChat(t, channel, chatMessage("M2", "M1", "@local-"+member+" can you look?")+chatMessage("M3", "M1", "and this"))
				gone := filepath.Join(f.Workspace(), ".guildbotics/state/chat_state/local", member, "threads/C1/gone.json")
				replaceFixtureFile(t, gone, "{}")
				time.Sleep(time.Minute)
				f.RunService(t)
				eventually(t, "the member did not answer", func() bool { return len(replies(t, channel, "On it.")) > 0 })
				eventually(t, "input was left", func() bool { queue, _ := chatQueue(t, f); return len(queue) == 0 })
				if events := f.Call(t, "GET", schedulerURL+"/status", nil).JSON(t)["events"].(map[string]any); events["events_error_count"] != float64(0) {
					t.Errorf("reception %v", events)
				}
				stopScheduler(t, f, false)
				if turns := asked.given(); len(turns) != 1 || !slices.Equal(turns[0].Invocation.Payload.Prompt.EventIDs, []string{"C1:M2", "C1:M3"}) {
					t.Errorf("turns %+v", turns)
				}
				received := configValue(t, filepath.Join(f.Workspace(), ".guildbotics/state/chat_state/local", member, "channels/C1.json"))["processed_event_ids"]
				if !reflect.DeepEqual(received, []any{"C1:M2", "C1:M3"}) {
					t.Errorf("received %v", received)
				}
				if state := configValue(t, gone); state["backfill_disabled_reason"] != "thread_not_found" {
					t.Errorf("the thread that is gone: %v", state)
				}
			})
		})
	}
}

// A queue that cannot be read is no empty one: its member's input waits, and
// the file stays for a person to look at.
func TestAnUnreadableChatQueueIsKeptAndStartsNoRun(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		asked := &answering{text: "On it."}
		f, _ := runFixture(t, asked.guest)
		configureChat(t, f, "local")
		channel := chatChannel(f)
		replaceFixtureFile(t, channel, chatMessage("M1", "M1", "@local-"+member+" can you look?"))
		_, queue := chatQueue(t, f)
		replaceFixtureFile(t, queue, "null")
		f.RunService(t)
		eventually(t, "the unreadable queue was not reported", func() bool {
			events := f.Call(t, "GET", schedulerURL+"/status", nil).JSON(t)["events"].(map[string]any)
			return events["events_error_count"] != float64(0)
		})
		stopScheduler(t, f, false)
		if kept := string(fileBytes(t, queue)); kept != "null" || len(asked.given()) != 0 {
			t.Fatalf("queue %s, turns %v", kept, asked.given())
		}
	})
}

// A channel subscribed by its name before it exists is received once it
// appears, and the member answers in it.
func TestAChannelSubscribedByNameIsReceivedOnceItAppears(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		asked := &answering{text: "On it."}
		f, _ := runFixture(t, asked.guest)
		configureChat(t, f, "local")
		replaceFixtureFile(t, filepath.Join(f.Workspace(), ".guildbotics/config/team/members", member, "member.yml"),
			"is_active: true\nmessage_channels:\n- name: C1\n  chat: {enabled: true}\n")
		f.RunService(t)
		channel := chatChannel(f)
		replaceFixtureFile(t, channel, chatMessage("M1", "M1", "@local-"+member+" can you look?"))
		eventually(t, "the member did not answer in the new channel", func() bool { return len(replies(t, channel, "On it.")) == 1 })
		if reply := replies(t, channel, "On it.")[0]; reply["thread_id"] != "M1" {
			t.Fatalf("reply %v", reply)
		}
		stopScheduler(t, f, false)
	})
}

// chatInput is the queued form of a message of channel C1 the owner wrote
// at.
func chatInput(id, text, at string, mentions ...string) map[string]any {
	if mentions == nil {
		mentions = []string{}
	}
	return map[string]any{"event_id": "C1:" + id, "channel_id": "C1", "message_id": id, "thread_id": "M1", "occurred_at": at,
		"author_id": "owner", "text": text, "mentions": mentions, "is_bot_message": false, "is_thread_reply": id != "M1",
		"attempt_count": 0, "max_attempts": 5, "next_attempt_at": nil, "run_id": "", "last_error_category": "", "wake_cursor": "",
		"chat_participation": "strict", "status": nil}
}

// A chat turn whose run already completed is not run again: its input
// is settled as far as the run handled it, and the member's next turn
// reads only the input after that, as the thread says it now.
func TestACompletedChatRunIsSettledWithoutRunningAgainAndOnlyLaterInputFollows(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		asked := &answering{text: "On it."}
		f, _ := runFixture(t, asked.guest)
		configureChat(t, f, "local")
		channel := chatChannel(f)
		at := func(second int) string {
			return base.FormatRFC3339(time.Now().UTC().Truncate(time.Second).Add(time.Duration(second-10) * time.Second))
		}
		var history strings.Builder
		for i, text := range []string{"@local-" + member + " work", "more", "and this", "corrected", "followup"} {
			id := fmt.Sprintf("M%d", i+1)
			fmt.Fprintf(&history, `{"message_id":%q,"thread_id":"M1","author":"local-owner","text":%q,"occurred_at":%q}`+"\n", id, text, at(i+1))
		}
		replaceFixtureFile(t, channel, history.String())
		head := chatInput("M1", "@local-"+member+" work", at(1), "local-"+member)
		head["run_id"] = "prior-run"
		_, queue := chatQueue(t, f)
		finished := at(5)
		prior := observability.RunRecord{SchemaVersion: base.SharedRecordSchemaVersion, RunID: "prior-run", WorkKind: "chat",
			WorkIdentity:  observability.WorkIdentity{"service": "local", "channel_id": "C1", "thread_id": "M1", "event_id": "C1:M1"},
			ExecutionMode: observability.Autonomous, MemberID: member, DeviceID: "device", Source: "event_queue", Attributes: map[string]string{},
			StartedAt: at(4), FinishedAt: &finished, Status: observability.Succeeded,
			Result: &observability.RunResult{SubjectType: "chat", SubjectID: "local:C1:M1", Status: observability.Done},
			ProviderEvidence: []any{
				map[string]any{"type": "chat_batch", "payload": map[string]any{"event_ids": []any{"C1:M1", "C1:M2"}}},
				map[string]any{"type": "chat_updates", "payload": map[string]any{"event_ids": []any{"C1:M3"}}},
				map[string]any{"type": "chat_reply", "payload": map[string]any{"text": "answered"}},
			}}
		if err := base.NewSharedWrites(filepath.Join(f.Root, "identity"), f.Workspace()).Transaction(func(w *base.Writer) error {
			if _, err := observability.OpenRunStore(f.Workspace()).Start(w, prior, observability.Redactor{}); err != nil {
				return err
			}
			return w.WriteJSON(queue, map[string]any{"schema_version": base.SharedRecordSchemaVersion, "events": []any{
				head, chatInput("M2", "more", at(2)), chatInput("M3", "and this", at(3)), chatInput("M4", "original", at(4))}})
		}); err != nil {
			t.Fatal(err)
		}
		recorded := must(observability.OpenRunStore(f.Workspace()).Read("prior-run"))
		f.RunService(t)
		eventually(t, "the later input got no turn", func() bool { return len(replies(t, channel, "On it.")) == 1 })
		eventually(t, "input was left", func() bool { queue, _ := chatQueue(t, f); return len(queue) == 0 })
		stopScheduler(t, f, false)
		turns := asked.given()
		if len(turns) != 1 {
			t.Fatalf("turns %v", turns)
		}
		turn := turns[0].Invocation
		if turn.Work.Chat.EventID != "C1:M4" || !slices.Equal(turn.Payload.Prompt.EventIDs, []string{"C1:M4", "C1:M5"}) ||
			turn.Payload.Prompt.Messages[0].Content != "corrected" {
			t.Fatalf("turn %+v", turn)
		}
		if after := must(observability.OpenRunStore(f.Workspace()).Read("prior-run")); !reflect.DeepEqual(after, recorded) {
			t.Fatalf("the completed run changed: %+v -> %+v", *recorded, *after)
		}
	})
}

// A failed chat turn is tried again under the same run: the retry reads
// the thread as it is then, edits and new input included, and the run
// keeps what its earlier attempt did.
func TestAFailedChatTurnIsRetriedWithTheThreadAsItIsAndKeepsItsEarlierActions(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		asked := &answering{text: "On it."}
		at := base.FormatRFC3339(time.Now().UTC())
		var channel string
		f, _ := runFixture(t, func(ctx context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
			if len(asked.given()) > 0 {
				return asked.guest(ctx, e)
			}
			turn, err := turnOf(e)
			if err != nil {
				return wire.CommandReplyJson{}, err
			}
			asked.mu.Lock()
			asked.turns = append(asked.turns, turn)
			asked.mu.Unlock()
			if _, _, err := hostCall(ctx, e, "member", map[string]any{"arguments": []string{"chat", "updates", "--person", member}}); err != nil {
				return wire.CommandReplyJson{}, err
			}
			if err := hostMember(ctx, e, "Partly done.", "chat", "reply", "--channel-id", "C1", "--thread-id", "M1"); err != nil {
				return wire.CommandReplyJson{}, err
			}
			// The owner edits the question and adds to it while the turn runs.
			file, err := os.OpenFile(channel, os.O_APPEND|os.O_WRONLY, 0)
			if err == nil {
				_, err = fmt.Fprintf(file, `{"message_id":"M1","thread_id":"M1","author":"local-owner","text":"@local-%s edited","occurred_at":%q}`+"\n%s",
					member, at, chatMessage("M3", "M1", "new work"))
				err = errors.Join(err, file.Close())
			}
			return wire.CommandReplyJson{}, errors.Join(err, errors.New("fixture failure"))
		})
		channel = chatChannel(f)
		configureChat(t, f, "local")
		replaceFixtureFile(t, channel, fmt.Sprintf(`{"message_id":"M1","thread_id":"M1","author":"local-owner","text":"@local-%s original","occurred_at":%q}`+"\n",
			member, at)+chatMessage("M2", "M1", "correction"))
		f.RunService(t)
		eventually(t, "the turn was not retried", func() bool { return len(replies(t, channel, "On it.")) == 1 })
		eventually(t, "input was left", func() bool { queue, _ := chatQueue(t, f); return len(queue) == 0 })
		stopScheduler(t, f, false)
		turns := asked.given()
		if len(turns) != 2 {
			t.Fatalf("turns %v", turns)
		}
		retry := turns[1].Invocation
		ids := retry.Payload.Prompt.EventIDs
		if retry.RunID != turns[0].Invocation.RunID || retry.Payload.Prompt.Messages[0].Content != "@"+member+" edited" ||
			len(ids) != 4 || !slices.Equal(ids[:2], []string{"C1:M1", "C1:M2"}) || !slices.Contains(ids[2:], "C1:M3") {
			t.Fatalf("retry %+v", retry)
		}
		record := must(observability.OpenRunStore(f.Workspace()).Read(retry.RunID))
		var batches []int
		replied := 0
		for _, raw := range record.ProviderEvidence {
			item := raw.(map[string]any)
			switch item["type"] {
			case "chat_batch":
				batches = append(batches, len(item["payload"].(map[string]any)["event_ids"].([]any)))
			case "chat_reply":
				replied++
			}
		}
		if !slices.Equal(batches, []int{2, 4}) || replied != 2 || record.Result == nil {
			t.Fatalf("run %+v", record)
		}
	})
}

// configureSlack makes f's chat the Slack whose Web API is at api, its member subscribed to
// channel C0GENERAL with its own app and bot tokens.
func configureSlack(t *testing.T, f *servertest.Fixture, api string) {
	t.Helper()
	configureChat(t, f, "slack")
	replaceFixtureFile(t, filepath.Join(f.Workspace(), ".guildbotics/config/team/project.yml"),
		"name: Fixture\nlanguage: en\nservices: {chat_service: {name: slack, base_url: "+api+"}}\n")
	replaceFixtureFile(t, filepath.Join(f.Workspace(), ".guildbotics/config/team/members", member, "member.yml"),
		"is_active: true\nmessage_channels:\n- name: general\n  chat: {channel_id: C0GENERAL}\n")
	identity := filepath.Join(f.Root, "identity")
	secrets := must(config.NewSecretStore(base.NewSharedWrites(identity, f.Workspace()), config.IdentityScope,
		config.DeviceKey{MachineRoot: filepath.Dir(f.Data()), Keychain: f.Keys}))
	if err := secrets.SetMany(map[string]string{
		config.PersonSecretName(member, "SLACK_APP_TOKEN"): "xapp-fixture",
		config.PersonSecretName(member, "SLACK_BOT_TOKEN"): "xoxb-fixture",
	}); err != nil {
		t.Fatal(err)
	}
}

// A mention over Socket Mode is acknowledged, and the member's reply goes
// to its thread through the Web API; each call carries the member's own
// token of its kind.
func TestASlackMentionOverSocketModeIsAckedAndGetsTheMembersReply(t *testing.T) {
	t.Parallel()
	slack := slacktest.New(t)
	slack.BotUsers = map[string]string{"Bearer xoxb-peer": "U0PEER"}
	ts := fmt.Sprintf("%d.000100", time.Now().Unix())
	asked := map[string]any{"type": "message", "channel": "C0GENERAL", "user": "U0PEER", "bot_id": "B1", "text": "<@U01234567> from <@U0PEER>", "ts": ts}
	slack.SetMessages(asked, map[string]any{"type": "message", "channel": "C0GENERAL", "thread_ts": ts, "ts": ts + "1", "user": "U0OTHER", "bot_id": "B2", "text": "hello"})
	envelope := must(json.Marshal(map[string]any{"type": "events_api", "envelope_id": "E1", "payload": map[string]any{"event": asked}}))
	slack.Queue(slacktest.Socket{Frames: []string{`{"type":"hello"}`, string(envelope)}})
	replier := &answering{text: "@peer On it. @agent_1"}
	pkg := must(filepath.Abs("../../../../guildbotics"))
	f, _ := runFixtureIn(t, servertest.New(t, servertest.Options{Guest: envtest.Guest(replier.guest), Package: pkg, ChatTransport: slack.Transport}), pkg)
	configureSlack(t, f, slacktest.Base)
	identity := filepath.Join(f.Root, "identity")
	addAgent(t, f, "away", "Away", false)
	replaceFixtureFile(t, configPath(f, "team/members/away/member.yml"), "is_active: false\nmessage_channels: [{name: general, chat: {channel_id: C0GENERAL}}]\n")
	for _, id := range []string{"peer", "missing"} {
		replaceFixtureFile(t, filepath.Join(identity, ".guildbotics/config/team/members", id, "identity.yml"), "person_id: "+id+"\nname: "+id+"\nperson_type: agent\n")
		replaceFixtureFile(t, filepath.Join(f.Workspace(), ".guildbotics/config/team/members", id, "member.yml"), "is_active: true\n")
	}
	secrets := must(config.NewSecretStore(base.NewSharedWrites(identity, f.Workspace()), config.IdentityScope, config.DeviceKey{MachineRoot: filepath.Dir(f.Data()), Keychain: f.Keys}))
	if err := secrets.SetMany(map[string]string{config.PersonSecretName("away", "SLACK_BOT_TOKEN"): "xoxb-away", config.PersonSecretName("peer", "SLACK_BOT_TOKEN"): "xoxb-peer"}); err != nil {
		t.Fatal(err)
	}
	f.RunService(t)
	var reply *slacktest.Call
	eventually(t, "the member did not reply", func() bool {
		for _, call := range slack.Calls() {
			if call.Method == "chat.postMessage" {
				reply = &call
				return true
			}
		}
		return false
	})
	stopScheduler(t, f, false)
	if acks := slack.Acks(); !slices.Equal(acks, []string{"E1"}) {
		t.Fatalf("acks %v", acks)
	}
	prompt := replier.given()[0].Invocation.Payload.Prompt
	if len(prompt.Messages) != 2 || prompt.Messages[1].Author != "agent_1" || prompt.Messages[0].Author != "peer" || prompt.Messages[0].Content != "@"+member+" from @peer" {
		t.Errorf("prompt %+v", prompt)
	}
	if reply.Form.Get("channel") != "C0GENERAL" || reply.Form.Get("thread_ts") != ts || reply.Form.Get("text") != "<@U0PEER> On it. agent_1" {
		t.Fatalf("reply %v", reply.Form)
	}
	for _, call := range slack.Calls() {
		if call.Method == "auth.test" && call.Authorization == "Bearer xoxb-peer" {
			continue
		}
		kind := "xoxb"
		if call.Method == "apps.connections.open" {
			kind = "xapp"
		}
		if call.Authorization != "Bearer "+kind+"-fixture" {
			t.Fatalf("%s carried %q", call.Method, call.Authorization)
		}
	}
}

// While several people are registered, their posts instruct nothing and are
// read as an unregistered person's. The member still reaches them by name.
func TestAReplyMentionsAPersonWhoInstructsNothing(t *testing.T) {
	t.Parallel()
	replier := &answering{text: "@owner which one? @user_1"}
	f, _ := runFixture(t, replier.guest)
	configureChat(t, f, "local")
	addAgent(t, f, "ken", "Ken", true)
	replaceFixtureFile(t, filepath.Join(f.Root, "identity/.guildbotics/config/team/members/guest/identity.yml"), "person_id: guest\nname: Guest\nperson_type: human\n")
	channel := chatChannel(f)
	replaceFixtureFile(t, channel, chatMessage("M1", "M1", "Pick one.")+
		strings.ReplaceAll(chatMessage("M2", "M1", "@local-"+member+" ask the owner"), "local-owner", "local-ken"))
	f.RunService(t)
	eventually(t, "the member did not reply", func() bool { return len(chatLines(t, channel)) == 3 })
	stopScheduler(t, f, false)
	if got := replier.given()[0].Invocation.Payload.Prompt.Messages; got[0].Author != "user_1" {
		t.Errorf("messages %+v", got)
	}
	if said := chatLines(t, channel)[2]["text"]; said != "@local-owner which one? user_1" {
		t.Errorf("said %v", said)
	}
}

// A person who was made an AI member keeps the account in the file until it is
// saved again: their posts are no instructions of that member.
func TestASlackAccountLeftInAnAIMembersFileStartsNoRun(t *testing.T) {
	t.Parallel()
	slack := slacktest.New(t)
	now := time.Now().Unix()
	frames := []string{`{"type":"hello"}`}
	for i, author := range []string{"U0FORMER", "U0OWNER"} {
		asked := map[string]any{"type": "message", "channel": "C0GENERAL", "user": author, "text": "<@U01234567> please do", "ts": fmt.Sprintf("%d.00010%d", now, i)}
		if i == 0 {
			slack.SetMessages(asked)
		}
		frames = append(frames, string(must(json.Marshal(map[string]any{"type": "events_api", "envelope_id": author, "payload": map[string]any{"event": asked}}))))
	}
	slack.Queue(slacktest.Socket{Frames: frames})
	asked := &answering{text: "On it."}
	pkg := must(filepath.Abs("../../../../guildbotics"))
	f, _ := runFixtureIn(t, servertest.New(t, servertest.Options{Guest: envtest.Guest(asked.guest), Package: pkg, ChatTransport: slack.Transport}), pkg)
	configureSlack(t, f, slacktest.Base)
	addAgent(t, f, "former", "Former", true)
	replaceFixtureFile(t, filepath.Join(f.Root, "identity/.guildbotics/config/team/members/former/identity.yml"),
		"person_id: former\nname: Former\nperson_type: agent\naccount_info: {slack_user_id: U0FORMER}\n")
	f.RunService(t)
	posted := func() []string {
		var threads []string
		for _, call := range slack.Calls() {
			if call.Method == "chat.postMessage" {
				threads = append(threads, call.Form.Get("thread_ts"))
			}
		}
		return threads
	}
	eventually(t, "the member did not reply", func() bool { return len(posted()) > 0 })
	stopScheduler(t, f, false)
	if threads := posted(); !slices.Equal(threads, []string{fmt.Sprintf("%d.000101", now)}) {
		t.Fatalf("replied in %v", threads)
	}
}

// An app token Slack refuses shows the member as failed authentication in
// the reception's status while the service runs.
func TestASlackAppTokenIsReportedAsMissingOrRejected(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		slack := slacktest.New(t)
		slack.Reply("apps.connections.open", http.StatusOK, map[string]any{"ok": false, "error": "invalid_auth"})
		f := servertest.New(t, servertest.Options{ChatTransport: slack.Transport})
		configureSlack(t, f, slacktest.Base)
		chatAgent(t, f, member)
		chatAgent(t, f, "river")
		replaceFixtureFile(t, configPath(f, "team/members/river/member.yml"), "is_active: true\nmessage_channels:\n- name: general\n  chat: {channel_id: C0GENERAL}\n")
		if start := f.Call(t, "POST", schedulerURL+"/start", map[string]any{}); start.Status != 200 {
			t.Fatalf("start %d %s", start.Status, start.Body)
		}
		for range 100 {
			synctest.Wait()
			events := f.Call(t, "GET", schedulerURL+"/status", nil).JSON(t)["events"].(map[string]any)
			if events["events_auth_failed_count"] == float64(1) && events["events_missing_credential_count"] == float64(1) {
				if !reflect.DeepEqual(events["events_missing_credential_persons"], []any{"river"}) {
					t.Fatal(events)
				}
				if people := events["events_auth_failed_persons"].([]any); len(people) != 1 || people[0] != member {
					t.Fatal(events)
				}
				if stopped := stopScheduler(t, f, false)["events"].(map[string]any); stopped["events_auth_failed_count"] != float64(0) {
					t.Fatal(stopped)
				}
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		stopScheduler(t, f, false)
		t.Fatal("the refused app token was not shown")
	})
}

func TestChatRunsAnotherThreadBeforeTakingTheNextMessageOfTheActiveThread(t *testing.T) {
	t.Parallel()
	started := make(chan wire.ChatSubject, 3)
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	f, _ := runFixture(t, func(ctx context.Context, entry environment.Entry) (wire.CommandReplyJson, error) {
		turn, err := turnOf(entry)
		if err != nil {
			return wire.CommandReplyJson{}, err
		}
		subject := turn.Invocation.Work.Chat
		started <- subject
		if subject.EventID == "C1:M1" {
			select {
			case <-ctx.Done():
				return wire.CommandReplyJson{}, ctx.Err()
			case <-release:
			}
		}
		if err := hostMember(ctx, entry, "No reply needed.", "chat", "noop"); err != nil {
			return wire.CommandReplyJson{}, err
		}
		return wire.CommandReplyJson{}, hostMember(ctx, entry, "Done.", "chat", "complete", "--status", "done")
	})
	t.Cleanup(unblock)
	configureChat(t, f, "local")
	channel := chatChannel(f)
	address := "@local-" + member + " "
	replaceFixtureFile(t, channel, chatMessage("M1", "M1", address+"first"))
	f.RunService(t)
	next := func(id string) {
		t.Helper()
		select {
		case subject := <-started:
			if subject.EventID != id {
				t.Fatalf("got %s before %s", subject.EventID, id)
			}
		case <-time.After(15 * time.Second):
			t.Fatalf("%s did not start", id)
		}
	}
	next("C1:M1")
	appendChat(t, channel, chatMessage("M2", "M1", address+"follow-up")+chatMessage("M3", "M3", address+"independent"))
	next("C1:M3")
	unblock()
	next("C1:M2")
	stopScheduler(t, f, false)
}

// The first guest has no provider waiter. Its chat input must survive the end
// of that run, and only the member doing the work should report the outcome.
func TestLocalChatInstructionResumesTicketAndRepliesOnce(t *testing.T) {
	testLocalChatInstruction(t, false)
}

func TestLocalChatForwardResumesAskingTicket(t *testing.T) {
	testLocalChatInstruction(t, true)
}

func testLocalChatInstruction(t *testing.T, explicit bool) {
	t.Parallel()
	var ticket string
	original := "@local-" + member + " change the order"
	forwarded := make(chan struct{})
	tickets := make(chan string, 4)
	guest := envtest.Guest(func(ctx context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
		req, err := envtest.Request(e)
		if err != nil || req.Invocation == nil {
			return wire.CommandReplyJson{}, err
		}
		inv := req.Invocation
		if inv.TriggerType == "chat" {
			_, answer, err := hostCall(ctx, e, "member", map[string]any{"arguments": []string{"chat", "updates", "--person", member}})
			if err != nil || answer["result"].(map[string]any)["exit_code"] != float64(0) {
				return wire.CommandReplyJson{}, fmt.Errorf("updates: %v %v", answer, err)
			}
			if explicit {
				_, answer, err = hostCall(ctx, e, "member", map[string]any{"arguments": []string{"task", "forward", "--person", member, "--kind", "ticket", "--url", ticket}})
				if err != nil || answer["result"].(map[string]any)["exit_code"] != float64(0) {
					return wire.CommandReplyJson{}, fmt.Errorf("forward: %v %v", answer, err)
				}
				// The run tells a model what it passed on, by name.
				_, answer, err = hostCall(ctx, e, "evidence", map[string]any{})
				if told := string(must(json.Marshal(answer))); err != nil || !strings.Contains(told, ticket) || strings.Contains(told, "local-") {
					return wire.CommandReplyJson{}, fmt.Errorf("evidence: %s %v", told, err)
				}
			} else if err := hostMember(ctx, e, "ignored", "ticket", "comment", "--url", ticket); err == nil || !strings.Contains(err.Error(), "original messages") {
				return wire.CommandReplyJson{}, fmt.Errorf("chat write: %v", err)
			}
			err = hostMember(ctx, e, "Forwarded.", "chat", "complete", "--status", "done")
			close(forwarded)
			return wire.CommandReplyJson{}, err
		}
		if inv.TriggerType != "ticket" {
			return wire.CommandReplyJson{}, nil
		}
		tickets <- inv.RunID
		summary, status := "Which order?", "asking"
		if raw := inv.Payload["chat_instructions"]; len(raw) > 0 {
			var batch []map[string]string
			if err := json.Unmarshal(raw, &batch); err != nil || len(batch) != 1 || batch[0]["text"] != "@"+member+" change the order" || batch[0]["author_id"] != "owner" || batch[0]["thread_id"] != "M1" || explicit && batch[0]["event_id"] != "C1:M2" {
				return wire.CommandReplyJson{}, fmt.Errorf("input: %s", raw)
			}
			summary, status = "Order changed.", "done"
		} else if !explicit {
			select {
			case <-forwarded:
			case <-ctx.Done():
				return wire.CommandReplyJson{}, ctx.Err()
			}
		}
		if err := hostMember(ctx, e, summary, "ticket", "comment", "--url", ticket); err != nil {
			return wire.CommandReplyJson{}, err
		}
		return wire.CommandReplyJson{}, hostMember(ctx, e, summary, "task", "complete", "--status", status)
	})
	clock := &manualClock{now: time.Now()}
	ticks := make(chan time.Time, 1)
	pkg := must(filepath.Abs("../../../../guildbotics"))
	f, _ := runFixtureIn(t, servertest.New(t, servertest.Options{
		Guest: guest, Package: pkg, Now: clock.Now,
		SchedulerTick: func(time.Duration) <-chan time.Time { return ticks },
	}), pkg)
	s, path := patrolFixture(t, f)
	ticket = readyFixtureTicket(t, s, path, "Order")
	root := filepath.Join(f.Workspace(), ".guildbotics")
	replaceFixtureFile(t, filepath.Join(root, "config/team/members", member, "member.yml"), "is_active: true\nroutine_commands: ["+patrol+"]\nmessage_channels:\n- name: general\n  chat: {channel_id: C1}\n")
	replaceFixtureFile(t, filepath.Join(root, "local/service.yml"), "scheduled: false\nroutine: true\nevent_queue: true\nroutine_interval_minutes: 60\n")
	addOwner(t, f)
	channel := chatChannel(f)
	if explicit {
		replaceFixtureFile(t, channel, chatMessage("M1", "M1", "Which order?"))
	} else {
		replaceFixtureFile(t, channel, chatMessage("M1", "M1", original))
	}
	f.RunService(t)
	defer stopScheduler(t, f, true)
	poll := func() {
		select {
		case ticks <- clock.Now():
		default:
		}
	}
	runs := observability.OpenRunStore(f.Workspace())
	asked := func() bool {
		for _, r := range must(runs.MemberRecords(member)) {
			if r.WorkIdentity["ticket_url"] == ticket && r.FinishedAt != nil && r.Result != nil && r.Result.Status == observability.Asking {
				return true
			}
		}
		return false
	}
	if explicit {
		// Unprocessed messages in the same thread are forwarded together.
		store := chat.Store{Writes: base.NewSharedWrites(filepath.Join(f.Root, "identity"), f.Workspace())}
		eventually(t, "ticket did not ask or M1 was not processed", func() bool {
			poll()
			cursor, _, err := store.ReadQueue("local", member, "C1")
			if err != nil {
				t.Fatal(err)
			}
			processed, _ := cursor["processed_event_ids"].([]any)
			return slices.Contains(processed, any("C1:M1")) && asked()
		})
		appendChat(t, channel, chatMessage("M2", "M1", original))
	}
	eventually(t, "no reply to the original thread", func() bool {
		if len(replies(t, channel, "Order changed.")) > 0 {
			return true
		}
		select {
		case <-forwarded:
			// Only retry instruction selection between the two ticket runs.
			if len(tickets) == 1 && asked() {
				clock.Advance(5 * time.Second)
			}
		default:
		}
		poll()
		return false
	})
	eventually(t, "forwarding chat did not finish", func() bool {
		for _, r := range must(observability.OpenRunStore(f.Workspace()).MemberRecords(member)) {
			if r.WorkKind != "chat" || r.FinishedAt == nil {
				continue
			}
			if r.Status != observability.Succeeded || r.Result == nil || r.Result.Status != observability.Done {
				t.Fatalf("forwarding chat %s: %s, result %+v", r.RunID, r.Status, r.Result)
			}
			return true
		}
		return false
	})
	got := replies(t, channel, "Order changed.")
	if len(got) != 1 || got[0]["thread_id"] != "M1" || len(tickets) != 2 {
		t.Fatal(got, len(tickets))
	}
	first, second := <-tickets, <-tickets
	if first == second {
		t.Fatal("reused run ID", first)
	}
}

func TestOwnerStopsChatThread(t *testing.T) {
	t.Parallel()
	turns := make(chan chatTurn, 4)
	f, _ := runFixture(t, func(ctx context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
		turn, err := turnOf(e)
		if err != nil {
			return wire.CommandReplyJson{}, err
		}
		turns <- turn
		<-ctx.Done()
		return wire.CommandReplyJson{}, ctx.Err()
	})
	configureChat(t, f, "local")
	channel := chatChannel(f)
	address := "@local-" + member + " "
	replaceFixtureFile(t, channel, chatMessage("M1", "M1", address+"first"))
	f.RunService(t)
	next := func(thread string, events ...string) string {
		t.Helper()
		select {
		case turn := <-turns:
			if got := turn.Invocation.Work.Chat.ThreadID; got != thread {
				t.Fatalf("started %s, want %s", got, thread)
			}
			if got := turn.Invocation.Payload.Prompt.EventIDs; !slices.Equal(got, events) {
				t.Fatalf("events %v, want %v", got, events)
			}
			return turn.Invocation.RunID
		case <-time.After(15 * time.Second):
			t.Fatalf("no run for %s", thread)
			return ""
		}
	}
	id := next("M1", "C1:M1")
	controlRun(t, f, id, "stop")
	appendChat(t, channel, chatMessage("M2", "M1", address+"follow-up")+chatMessage("M3", "M3", address+"independent"))
	next("M3", "C1:M3")
	controlRun(t, f, id, "resume")
	next("M1", "C1:M1", "C1:M2")
	stopScheduler(t, f, true)
}

func TestMemberStatusWhileSharingChatThread(t *testing.T) {
	t.Run("completion", func(t *testing.T) { testSharedChatThread(t, false) })
	t.Run("pause", func(t *testing.T) { testSharedChatThread(t, true) })
}

func nextChatTurn(t *testing.T, turns <-chan chatTurn) chatTurn {
	t.Helper()
	select {
	case turn := <-turns:
		return turn
	case <-time.After(15 * time.Second):
		t.Fatal("no chat run")
		return chatTurn{}
	}
}

func sharedChatGuest(turns chan<- chatTurn, release <-chan struct{}) envtest.Guest {
	return func(ctx context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
		turn, err := turnOf(e)
		if err != nil {
			return wire.CommandReplyJson{}, err
		}
		turns <- turn
		select {
		case <-ctx.Done():
			return wire.CommandReplyJson{}, ctx.Err()
		case <-release:
		}
		if err := hostMember(ctx, e, "No reply needed.", "chat", "noop"); err != nil {
			return wire.CommandReplyJson{}, err
		}
		return wire.CommandReplyJson{}, hostMember(ctx, e, "Done.", "chat", "complete", "--status", "done")
	}
}

func testSharedChatThread(t *testing.T, pause bool) {
	t.Parallel()
	turns := make(chan chatTurn, 4)
	release := make(chan struct{})
	f, _ := runFixture(t, sharedChatGuest(turns, release))
	configureChat(t, f, "local")
	addAgent(t, f, "helper", "Helper", true)
	replaceFixtureFile(t, configPath(f, "team/members/helper/member.yml"), "is_active: true\nmessage_channels:\n- name: general\n  chat: {channel_id: C1}\n")
	channel := chatChannel(f)
	address := "@local-" + member + " "
	replaceFixtureFile(t, channel, chatMessage("M1", "M1", address+"@local-helper both"))
	f.RunService(t)
	defer stopScheduler(t, f, true)
	next := func() chatTurn { return nextChatTurn(t, turns) }
	first := next()
	names := map[string]string{member: "Fixture Member", "helper": "Helper"}
	owner := strings.TrimPrefix(first.Invocation.Work.Chat.SelfUserID, "local-")
	other := "helper"
	if owner == other {
		other = member
	}
	status := func() map[string]any { return f.Call(t, "GET", api.Prefix+"/members/status", nil).JSON(t) }
	check := func(paused bool) {
		t.Helper()
		want := []any{map[string]any{"person_id": other, "owner": names[owner], "channel": "C1", "thread": "M1", "paused": paused}}
		var got any
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
			got = status()["thread_waits"]
			if reflect.DeepEqual(got, want) {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("waits %v, want %v", got, want)
	}
	check(false)
	if pause {
		controlRun(t, f, first.Invocation.RunID, "stop")
		check(true)
		controlRun(t, f, first.Invocation.RunID, "resume")
		next()
		if nextStatus := status(); len(nextStatus["paused_works"].([]any)) != 0 {
			t.Fatal("thread still paused")
		}
		return
	}
	release <- struct{}{}
	second := next()
	current := status()
	active := current["active_works"].([]any)
	if second.Invocation.Work.Chat.SelfUserID != "local-"+other || len(current["thread_waits"].([]any)) != 0 ||
		len(active) != 1 || active[0].(map[string]any)["person_id"] != other || active[0].(map[string]any)["id"] != second.Invocation.RunID {
		t.Fatalf("handoff: %v", current)
	}
	release <- struct{}{}
	appendChat(t, channel, chatMessage("M2", "M2", address+"alone"))
	if next().Invocation.Work.Chat.ThreadID != "M2" {
		t.Fatal("single mention did not start")
	}
	self := strings.Replace(chatMessage("M4", "M2", "@local-helper self"), `"author":"local-owner"`, `"author":"local-helper"`, 1)
	appendChat(t, channel, chatMessage("M3", "M2", address+"more")+self)
	store := chat.Store{Writes: base.NewSharedWrites(filepath.Join(f.Root, "identity"), f.Workspace())}
	eventually(t, "helper did not receive the reply", func() bool {
		_, queue, err := store.ReadQueue("local", "helper", "C1")
		if err != nil {
			t.Fatal(err)
		}
		rows, _ := queue["events"].([]any)
		for _, id := range []string{"C1:M3", "C1:M4"} {
			if !slices.ContainsFunc(rows, func(row any) bool { return row.(map[string]any)["event_id"] == id }) {
				return false
			}
		}
		return true
	})
	if len(status()["thread_waits"].([]any)) != 0 {
		t.Fatal("unexpected wait for single mention")
	}
}

type sharedThreadTransport struct {
	http.RoundTripper
	selected atomic.Int32
	ready    chan struct{}
}

func (s *sharedThreadTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// Both dispatchers must pass ThreadBusy before either run can start.
	if strings.HasSuffix(req.URL.Path, "/conversations.replies") {
		if s.selected.Add(1) == 2 {
			close(s.ready)
		}
		select {
		case <-s.ready:
		case <-req.Context().Done():
			return nil, req.Context().Err()
		}
	}
	return s.RoundTripper.RoundTrip(req)
}

func TestMemberStatusWhileSharingSlackThread(t *testing.T) {
	t.Parallel()
	slack := slacktest.New(t)
	transport := &sharedThreadTransport{RoundTripper: slack.Transport, ready: make(chan struct{})}
	turns := make(chan chatTurn, 2)
	release := make(chan struct{})
	slack.BotUsers = map[string]string{"Bearer xoxb-peer": "U0PEER"}
	ts := fmt.Sprintf("%d.000100", time.Now().Unix())
	slack.SetMessages(map[string]any{"type": "message", "channel": "C0GENERAL", "user": "U0OWNER", "text": "<@U01234567> <@U0PEER> both", "ts": ts})
	pkg := must(filepath.Abs("../../../../guildbotics"))
	guest := sharedChatGuest(turns, release)
	f, _ := runFixtureIn(t, servertest.New(t, servertest.Options{Guest: guest, Package: pkg, ChatTransport: transport}), pkg)
	configureSlack(t, f, slacktest.Base)
	addAgent(t, f, "peer", "Peer", true)
	replaceFixtureFile(t, configPath(f, "team/members/peer/member.yml"), "is_active: true\nmessage_channels:\n- name: general\n  chat: {channel_id: C0GENERAL}\n")
	secrets := must(config.NewSecretStore(base.NewSharedWrites(filepath.Join(f.Root, "identity"), f.Workspace()), config.IdentityScope, config.DeviceKey{MachineRoot: filepath.Dir(f.Data()), Keychain: f.Keys}))
	if err := secrets.SetMany(map[string]string{config.PersonSecretName("peer", "SLACK_BOT_TOKEN"): "xoxb-peer", config.PersonSecretName("peer", "SLACK_APP_TOKEN"): "xapp-peer"}); err != nil {
		t.Fatal(err)
	}
	f.RunService(t)
	defer stopScheduler(t, f, true)
	eventually(t, "no pending Slack mention", func() bool {
		status := f.Call(t, "GET", api.Prefix+"/members/status", nil).JSON(t)
		active := status["active_works"].([]any)
		if len(active) != 1 {
			return false
		}
		other, owner := "peer", "Fixture Member"
		if active[0].(map[string]any)["person_id"] == "peer" {
			other, owner = member, "Peer"
		}
		return reflect.DeepEqual(status["thread_waits"], []any{map[string]any{"person_id": other, "owner": owner, "channel": "C0GENERAL", "thread": ts, "paused": false}})
	})

	f.Call(t, "GET", api.Prefix+"/members/status", nil).JSON(t)
	lookups := 0
	for _, call := range slack.Calls() {
		if call.Method == "auth.test" {
			lookups++
		}
	}
	if lookups != 2 {
		t.Fatalf("got %d identity lookups, want one per member", lookups)
	}
	first := nextChatTurn(t, turns)
	release <- struct{}{}
	second := nextChatTurn(t, turns)
	status := f.Call(t, "GET", api.Prefix+"/members/status", nil).JSON(t)
	if first.Invocation.Work.Chat.SelfUserID == second.Invocation.Work.Chat.SelfUserID || len(status["thread_waits"].([]any)) != 0 {
		t.Fatalf("handoff: %v", status)
	}
}

func TestSlackRosterDiagnostics(t *testing.T) {
	slack := slacktest.New(t)
	pkg := must(filepath.Abs("../../../../guildbotics"))
	f, workspace := runFixtureIn(t, servertest.New(t, servertest.Options{Package: pkg, ChatTransport: slack.Transport}), pkg)
	configureSlack(t, f, slacktest.Base)
	replaceFixtureFile(t, configPath(f, "team/project.yml"), "language: en\nservices: {code_hosting_service: {name: branvil}, chat_service: {name: slack, base_url: "+slacktest.Base+"}}\n")
	f.API.StartSystemSession()
	previous := slog.Default()
	slog.SetDefault(f.API.Logger())
	defer slog.SetDefault(previous)
	addAgent(t, f, "unused", "Unused", true)
	addAgent(t, f, "away", "Away", false)
	addAgent(t, f, "missing", "Missing", true)
	replaceFixtureFile(t, configPath(f, "team/members/missing/member.yml"), "is_active: true\nmessage_channels: [{name: general, chat: {channel_id: C0GENERAL}}]\n")
	slack.Reply("auth.test", 200, map[string]any{"ok": false, "error": "invalid_auth", "detail": "private-response"})
	for range 2 {
		result := memberResult(t, f.Call(t, "POST", api.Prefix+"/member/run", protocol.MemberRequest{Version: base.BuildVersion(), WorkspaceID: workspace, Arguments: []string{"context", "--person", member, "--format", "json"}}))
		if result.ExitCode != 0 || !strings.Contains(result.Stdout, `"mention":"@unused"`) {
			t.Fatal(result.ExitCode, result.Stderr)
		}
	}
	logs := f.Call(t, "GET", api.Prefix+"/diagnostics/global", nil)
	warnings := map[string]int{}
	for _, raw := range logs.JSON(t)["records"].([]any) {
		row := raw.(map[string]any)
		message, _ := row["message"].(string)
		if row["level"] == "WARNING" && strings.HasPrefix(message, "cannot resolve Slack member") {
			warnings[message]++
		}
	}
	want := map[string]int{
		"cannot resolve Slack member person_id=" + member + " reason=invalid_auth":                       1,
		"cannot resolve Slack member person_id=missing reason=integrations.resources.missing_credential": 2,
	}
	if !reflect.DeepEqual(warnings, want) || strings.Contains(string(logs.Body), "private-response") || strings.Contains(string(logs.Body), "xoxb-fixture") {
		t.Fatal("unexpected warning or private data in diagnostics")
	}
}

func chatAgent(t *testing.T, f *servertest.Fixture, id string) {
	t.Helper()
	replaceFixtureFile(t, filepath.Join(f.Root, "identity", ".guildbotics/config/team/members", id, "identity.yml"), "person_id: "+id+"\nname: Fixture Member\nperson_type: agent\nprofile: {}\n")
}

type brokenChatTransport struct{ http.RoundTripper }

func (b brokenChatTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !strings.HasSuffix(req.URL.Path, "apps.connections.open") {
		return b.RoundTripper.RoundTrip(req)
	}
	panic("receiver test")
}

func TestReceiverPanicFailsEventsWhileSchedulerRuns(t *testing.T) {
	t.Parallel()
	f := servertest.New(t, servertest.Options{Package: toolPackage(t), ChatTransport: brokenChatTransport{slacktest.New(t).Transport}})
	configureSlack(t, f, slacktest.Base)
	chatAgent(t, f, member)
	f.RunService(t)
	defer stopScheduler(t, f, false)
	eventually(t, "receiver failure not reported", func() bool {
		view := f.Call(t, "GET", schedulerURL+"/status", nil).JSON(t)
		events := view["events"].(map[string]any)
		if events["state"] != "failed" {
			return false
		}
		if events["running"] != false || events["stopped_at"] == nil || events["error"] == nil || view["scheduler"].(map[string]any)["running"] != true {
			t.Fatal(view)
		}
		return hasReceiverAlert(t, f)
	})
	records := f.Call(t, "GET", api.Prefix+"/diagnostics/global", nil).JSON(t)["records"]
	if !slices.ContainsFunc(diagnosticRows(t, records), func(row any) bool { return diagnosticFields(t, row)["type"] == "events.failed" }) {
		t.Fatal("missing events.failed")
	}
}

func hasReceiverAlert(t *testing.T, f *servertest.Fixture) bool {
	for _, raw := range diagnosticRows(t, f.Call(t, "GET", api.Prefix+"/system-alerts", nil).JSON(t)["alerts"]) {
		alert := diagnosticFields(t, raw)
		if alert["code"] == "events_failed" && alert["severity"] == "critical" {
			return true
		}
	}
	return false
}

func TestHeartbeatWriteRecoversAndStopInvalidatesReadiness(t *testing.T) {
	t.Parallel()
	for _, blocked := range []bool{false, true} {
		t.Run(fmt.Sprintf("blocked=%t", blocked), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := servertest.New(t, servertest.Options{Package: toolPackage(t)})
				configureChat(t, f, "local")
				chatAgent(t, f, member)
				path := filepath.Join(f.Workspace(), ".guildbotics/local/chat-receivers")
				if blocked {
					replaceFixtureFile(t, path, "temporarily blocked")
				}
				f.RunService(t)
				if blocked {
					synctest.Wait()
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
				}
				beats := memberops.NewReceiverHeartbeat(f.Workspace())
				state := func() string { return beats.State("local", member, "C1", time.Now()) }
				eventually(t, "heartbeat did not recover", func() bool { return state() == "ready" })
				stopScheduler(t, f, false)
				if state() != "unavailable" || hasReceiverAlert(t, f) {
					t.Fatal("normal stop left readiness or a failure alert")
				}
			})
		})
	}
}

func TestIncompleteJudgmentWaitsWithoutSpendingAnAttempt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f, _ := runFixture(t, func(context.Context, environment.Entry) (wire.CommandReplyJson, error) {
			return wire.CommandReplyJson{Failure: &wire.CommandReplyJsonFailure{Type: "JudgmentIncomplete", Message: "input changed"}}, nil
		})
		configureChat(t, f, "local")
		replaceFixtureFile(t, chatChannel(f), chatMessage("M1", "M1", "@local-"+member+" can you look?"))
		f.RunService(t)
		defer stopScheduler(t, f, false)
		eventually(t, "judgment was not deferred", func() bool {
			queue, _ := chatQueue(t, f)
			if len(queue) != 1 || queue[0]["next_attempt_at"] == nil {
				return false
			}
			if queue[0]["attempt_count"] != float64(0) || serviceState(t, f)["cycle_failure_count"] != float64(0) {
				t.Fatal(queue)
			}
			return true
		})
	})
}

func TestChatLeftRunningDefersWithoutSpendingAnAttempt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		asked := &answering{text: "Duplicate"}
		f, _ := runFixture(t, asked.guest)
		configureChat(t, f, "local")
		at := base.FormatRFC3339(time.Now().UTC().Add(-time.Second))
		text := "@local-" + member + " work"
		replaceFixtureFile(t, chatChannel(f), chatMessage("M1", "M1", text))
		head := chatInput("M1", text, at, "local-"+member)
		head["run_id"] = "prior-run"
		_, queue := chatQueue(t, f)
		prior := observability.RunRecord{RunID: "prior-run", WorkKind: "chat", WorkIdentity: observability.WorkIdentity{"service": "local", "channel_id": "C1", "thread_id": "M1", "event_id": "C1:M1"}, ExecutionMode: observability.Autonomous, MemberID: member, DeviceID: "device", Source: "event_queue", StartedAt: at, Status: observability.Running}
		if err := base.NewSharedWrites(filepath.Join(f.Root, "identity"), f.Workspace()).Transaction(func(w *base.Writer) error {
			if _, err := observability.OpenRunStore(f.Workspace()).Start(w, prior, observability.Redactor{}); err != nil {
				return err
			}
			return w.WriteJSON(queue, map[string]any{"schema_version": base.SharedRecordSchemaVersion, "events": []any{head}})
		}); err != nil {
			t.Fatal(err)
		}
		f.RunService(t)
		eventually(t, "no retry", func() bool { q, _ := chatQueue(t, f); return len(q) == 1 && q[0]["next_attempt_at"] != nil })
		stopScheduler(t, f, true)
		q, _ := chatQueue(t, f)
		if len(asked.given()) != 0 || q[0]["attempt_count"] != float64(0) || q[0]["last_error_category"] != "provider_unavailable" || q[0]["run_id"] != "prior-run" {
			t.Fatal(q)
		}
	})
}
