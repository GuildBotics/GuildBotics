package chat

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/integrations"
	"guildbotics/go/internal/integrations/chattest"
	"guildbotics/go/internal/observability"
)

// room is a workspace whose local chat channel C1 the members read
// through their dispatchers, which share one chat state.
type room struct {
	t     *testing.T
	local string
	store Store
}

func newRoom(t *testing.T) *room {
	workspace := t.TempDir()
	return &room{t: t, local: filepath.Join(workspace, "local"), store: Store{Writes: base.NewSharedWrites(t.TempDir(), workspace)}}
}

// line is a message of channel C1 the owner wrote at second of the test's
// minute.
func line(id, thread, text string, second int) map[string]any {
	return map[string]any{"message_id": id, "thread_id": thread, "author": "owner", "text": text,
		"occurred_at": fmt.Sprintf("2026-11-05T00:00:%02dZ", second)}
}

// say makes lines channel C1's whole history.
func (r *room) say(lines ...map[string]any) {
	r.t.Helper()
	r.write(os.O_TRUNC, lines...)
}

// add appends lines to channel C1.
func (r *room) add(lines ...map[string]any) {
	r.t.Helper()
	r.write(os.O_APPEND, lines...)
}

func (r *room) write(mode int, lines ...map[string]any) {
	r.t.Helper()
	var text strings.Builder
	for _, row := range lines {
		data, err := json.Marshal(row)
		if err != nil {
			r.t.Fatal(err)
		}
		text.Write(append(data, '\n'))
	}
	path := filepath.Join(r.local, "chat", "C1.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		r.t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|mode, 0o600)
	if err != nil {
		r.t.Fatal(err)
	}
	_, err = file.WriteString(text.String())
	if err = errors.Join(err, file.Close()); err != nil {
		r.t.Fatal(err)
	}
}

// member is person's dispatcher, its chat behind faults the test can set.
func (r *room) member(person string, people ...Person) (Dispatcher, *chattest.Faults) {
	r.t.Helper()
	client, err := integrations.NewFactory(integrations.Config{ChatProvider: "local", PersonID: person, LocalRoot: r.local}, nil).ChatService()
	if err != nil {
		r.t.Fatal(err)
	}
	faults := chattest.New(client)
	return Dispatcher{Store: r.store, Service: "local", Person: person, Client: faults, Language: "en", People: people,
		Ready: func(string) bool { return true }}, faults
}

// receive gives person the messages of thread with the IDs, as its
// reception does.
func (r *room) receive(person, policy, thread string, ids ...string) {
	r.t.Helper()
	d, _ := r.member(person)
	for cursor := ""; ; {
		page, err := d.Client.ListThreadEvents(r.t.Context(), "C1", thread, cursor, 100)
		if err != nil {
			r.t.Fatal(err)
		}
		for _, event := range page.Events {
			if slices.Contains(ids, event.MessageID) {
				if err := r.store.receive("local", person, event, policy); err != nil {
					r.t.Fatal(err)
				}
			}
		}
		if cursor = page.Cursor; cursor == "" {
			return
		}
	}
}

// queue is the event IDs person has yet to handle in C1, and their rows.
func (r *room) queue(person string) ([]string, []map[string]any) {
	r.t.Helper()
	_, record, err := r.store.ReadQueue("local", person, "C1")
	if err != nil {
		r.t.Fatal(err)
	}
	rows, err := queuedRows(record)
	if err != nil {
		r.t.Fatal(err)
	}
	var ids []string
	for _, row := range rows {
		ids = append(ids, recordText(row, "event_id"))
	}
	return ids, rows
}

// notices are the reasons of the workflow statuses posted in thread.
func (r *room) notices(thread string) []base.WorkflowStatusReason {
	r.t.Helper()
	d, _ := r.member("observer")
	page, err := d.Client.ListThreadEvents(r.t.Context(), "C1", thread, "", 100)
	if err != nil {
		r.t.Fatal(err)
	}
	var reasons []base.WorkflowStatusReason
	for _, event := range page.Events {
		if event.Status != nil {
			reasons = append(reasons, event.Status.Reason())
		}
	}
	return reasons
}

// told is what the workflow statuses posted in thread say.
func (r *room) told(thread string) []string {
	r.t.Helper()
	d, _ := r.member("observer")
	page, err := d.Client.ListThreadEvents(r.t.Context(), "C1", thread, "", 100)
	if err != nil {
		r.t.Fatal(err)
	}
	var told []string
	for _, event := range page.Events {
		if event.Status != nil {
			told = append(told, fmt.Sprintf("%s %+v", event.Text, event.Status.Fields()))
		}
	}
	return told
}

// next is the batch d dispatches at now; want names its subject event, or
// is "" for none.
func next(t *testing.T, d Dispatcher, now time.Time, want string) *Batch {
	t.Helper()
	batch, err := d.Next(t.Context(), now)
	if err != nil {
		t.Fatal(err)
	}
	got := ""
	if batch != nil {
		got = batch.Invocation.Work.Chat.EventID
	}
	if got != want {
		t.Fatalf("dispatched %q, want %q", got, want)
	}
	return batch
}

// done completes batch as a run that handled what it was given.
func done(t *testing.T, d Dispatcher, batch *Batch, now time.Time, evidence ...any) {
	t.Helper()
	record := &observability.RunRecord{Result: &observability.RunResult{Status: observability.Done}, ProviderEvidence: evidence}
	if err := d.Complete(t.Context(), batch, record, batch.IDs, Failure{}, now); err != nil {
		t.Fatal(err)
	}
}

func failed(t *testing.T, d Dispatcher, batch *Batch, failure Failure, now time.Time) {
	t.Helper()
	if err := d.Complete(t.Context(), batch, nil, nil, failure, now); err != nil {
		t.Fatal(err)
	}
}

func prompt(t *testing.T, batch *Batch) map[string]any {
	t.Helper()
	var value map[string]any
	if err := json.Unmarshal(batch.Invocation.Payload["prompt"], &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func payloadText(t *testing.T, batch *Batch, key string) string {
	t.Helper()
	var value string
	if err := json.Unmarshal(batch.Invocation.Payload[key], &value); err != nil {
		t.Fatal(err)
	}
	return value
}

var dispatchNow = time.Date(2026, 11, 5, 0, 0, 5, 0, time.UTC)

// A failed head waits for its retry while other threads go on. A plain
// failure is tried again at once for a follower that arrives meanwhile,
// once; a rate limit is not. Its final failure tells the thread why and
// releases the head alone: the follower is then dispatched in turn.
func TestAFailedHeadWakesOnceForAFollowerAndItsFinalFailureReleasesOnlyIt(t *testing.T) {
	for _, test := range []struct {
		failure Failure
		reason  base.WorkflowStatusReason
	}{
		{Failure{Category: "failed"}, base.ReasonFailed},
		{Failure{Category: "rate_limited", At: "2099-01-01T00:00:00Z", Hint: "later"}, base.ReasonRateLimited},
	} {
		t.Run(test.failure.Category, func(t *testing.T) {
			r := newRoom(t)
			r.say(line("M1", "M1", "@local-aiko head", 1), line("M3", "M3", "@local-aiko other", 3))
			r.receive("aiko", "strict", "M1", "M1")
			r.receive("aiko", "strict", "M3", "M3")
			d, _ := r.member("aiko")
			head := next(t, d, dispatchNow, "C1:M1")
			failed(t, d, head, test.failure, dispatchNow)
			done(t, d, next(t, d, dispatchNow, "C1:M3"), dispatchNow)

			r.add(line("M2", "M1", "follower", 2))
			r.receive("aiko", "strict", "M1", "M2")
			woken := test.failure.Category == "failed"
			if !woken {
				next(t, d, dispatchNow.Add(time.Second), "")
			} else {
				retry := next(t, d, dispatchNow.Add(time.Second), "C1:M1")
				if retry.Invocation.RunID != head.Invocation.RunID || !slices.Equal(retry.IDs, []string{"C1:M1", "C1:M2"}) {
					t.Fatalf("woken retry %s %v", retry.Invocation.RunID, retry.IDs)
				}
				failed(t, d, retry, test.failure, dispatchNow.Add(time.Second))
				next(t, d, dispatchNow.Add(2*time.Second), "")
			}

			if err := d.Store.settle("local", "aiko", "C1", []string{"C1:M1"}, map[string]any{"attempt_count": 4, "next_attempt_at": nil}); err != nil {
				t.Fatal(err)
			}
			failed(t, d, next(t, d, dispatchNow, "C1:M1"), test.failure, dispatchNow)
			if ids, _ := r.queue("aiko"); !slices.Equal(ids, []string{"C1:M2"}) {
				t.Fatalf("after the final failure %v", ids)
			}
			if reasons := r.notices("M1"); !slices.Equal(reasons, []base.WorkflowStatusReason{test.reason}) {
				t.Fatalf("notices %v", reasons)
			}
			follower := next(t, d, dispatchNow, "C1:M2")
			done(t, d, follower, dispatchNow)
			if ids, _ := r.queue("aiko"); len(ids) != 0 {
				t.Fatalf("left %v", ids)
			}
		})
	}
}

func TestOnlyTheStrictThreadStarterGetsAnUnmentionedReply(t *testing.T) {
	for _, tc := range []struct{ person, policy, want string }{
		{"aiko", "strict", "C1:M3"},
		{"yuki", "strict", ""},
		{"aiko", "muted", ""},
	} {
		t.Run(tc.person+" "+tc.policy, func(t *testing.T) {
			r := newRoom(t)
			root := line("M1", "M1", "report", 1)
			root["author"] = "local-aiko"
			comment := line("M2", "M1", "thanks", 2)
			comment["author"] = "local-yuki"
			r.say(root, comment, line("M3", "M1", "what changed?", 3))
			r.receive(tc.person, tc.policy, "M1", "M3")
			d, _ := r.member(tc.person)
			next(t, d, dispatchNow, tc.want)
			if tc.want == "" {
				cursor, _, err := r.store.ReadQueue("local", tc.person, "C1")
				if err != nil || !slices.Equal(processed(cursor), []string{"C1:M3"}) {
					t.Fatalf("settled %v: %v", cursor, err)
				}
			}
		})
	}
}

// Only input the member's participation answers gets a run; the rest is
// settled. A run deferred before it starts spends no attempt.
func TestParticipationDecidesWhichInputGetsARunAndADeferredRunKeepsItsBudget(t *testing.T) {
	for _, test := range []struct {
		policy, text, author string
		run                  bool
	}{
		{"strict", "ambient", "owner", false},
		{"social", "ambient", "owner", true},
		{"muted", "@local-aiko work", "owner", true},
		{"social", "@other work", "owner", false},
		{"strict", "@local-aiko work", "local-aiko", false},
	} {
		t.Run(test.policy+" "+test.text+" by "+test.author, func(t *testing.T) {
			r := newRoom(t)
			asked := line("M1", "M1", test.text, 1)
			asked["author"] = test.author
			r.say(asked)
			r.receive("aiko", test.policy, "M1", "M1")
			d, _ := r.member("aiko")
			if !test.run {
				next(t, d, dispatchNow, "")
				cursor, _, err := r.store.ReadQueue("local", "aiko", "C1")
				if ids, _ := r.queue("aiko"); err != nil || len(ids) != 0 || !slices.Equal(processed(cursor), []string{"C1:M1"}) {
					t.Fatalf("settled %v %v: %v", ids, cursor, err)
				}
				return
			}
			failed(t, d, next(t, d, dispatchNow, "C1:M1"), Failure{Deferred: true}, dispatchNow)
			if _, rows := r.queue("aiko"); len(rows) != 1 || recordNumber(rows[0]["attempt_count"]) != 0 || rows[0]["next_attempt_at"] != nil {
				t.Fatalf("deferred %v", rows)
			}
			next(t, d, dispatchNow, "C1:M1")
		})
	}
}

// Threads whose input arrived at the same time go in the order of their
// IDs, and input already handled is settled without asking the provider.
func TestEqualTimeThreadsGoInIDOrderAndHandledInputNeverReachesTheProvider(t *testing.T) {
	r := newRoom(t)
	r.say(line("M2", "M2", "@local-aiko second", 1), line("M1", "M1", "@local-aiko first", 1))
	r.receive("aiko", "strict", "M2", "M2")
	r.receive("aiko", "strict", "M1", "M1")
	d, faults := r.member("aiko")
	done(t, d, next(t, d, dispatchNow, "C1:M1"), dispatchNow)
	done(t, d, next(t, d, dispatchNow, "C1:M2"), dispatchNow)

	// A redelivered copy of handled input.
	cursorPath, queuePath, err := r.store.channelFiles("local", "aiko", "C1")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.store.Writes.Transaction(func(w *base.Writer) error {
		row := map[string]any{"run_id": "unused"}
		page, err := d.Client.ListThreadEvents(t.Context(), "C1", "M1", "", 100)
		if err != nil {
			return err
		}
		if err := base.DecodeJSON(page.Events[0].Payload(), &row); err != nil {
			return err
		}
		return writeRecord(w, queuePath, map[string]any{"events": []any{row}})
	}); err != nil {
		t.Fatal(err)
	}
	calls := len(faults.Calls())
	faults.Fail("identity", "", base.ErrServiceFailed)
	next(t, d, dispatchNow, "")
	cursor, err := readRecord(cursorPath)
	if ids, _ := r.queue("aiko"); err != nil || len(ids) != 0 || !slices.Contains(processed(cursor), "C1:M1") || len(faults.Calls()) != calls {
		t.Fatalf("handled input %v %v %v: %v", ids, cursor, faults.Calls()[calls:], err)
	}
}

// A follow-up answers under the thread's participation, and its turn
// carries the labels, the teammates it may hand off to, the thread's
// recorded context and effort, and the message to react to: the latest
// one not the member's own.
func TestAFollowupCarriesItsLabelsHandoffCandidatesAndReactionTarget(t *testing.T) {
	people := []Person{
		{ID: "aiko", Name: "Aiko", Account: "local-aiko", Roles: map[string]any{"architect": map[string]any{}}},
		{ID: "yuki", Name: "Yuki", Account: "local-yuki", Roles: map[string]any{"design": map[string]any{"summary": "Design", "description": "UX"}}},
		{ID: "roleless", Name: "Roleless", Account: "other", Roles: map[string]any{}},
	}
	for _, policy := range []string{"strict", "social", "muted"} {
		for _, other := range []bool{false, true} {
			t.Run(fmt.Sprint(policy, other), func(t *testing.T) {
				r := newRoom(t)
				followup := "followup"
				if other {
					followup = "@local-yuki followup"
				}
				own := line("M3", "M1", "already finished", 3)
				own["author"] = "local-aiko"
				r.say(line("M1", "M1", "@local-aiko prior", 1), line("M2", "M1", followup, 2), own)
				r.receive("aiko", policy, "M1", "M2")
				d, faults := r.member("aiko", people...)
				if err := r.store.saveThread("local", "aiko", "C1", "M1", nil, func(state map[string]any) {
					state["effort"], state["thread_topic"], state["latest_focus"] = "high", "release", "review"
					state["handoffs"] = []any{map[string]any{"person_id": "yuki", "text": "prior request"}}
				}); err != nil {
					t.Fatal(err)
				}
				want := ""
				if !other && policy != "muted" {
					want = "C1:M2"
				}
				batch := next(t, d, dispatchNow, want)
				threads := 0
				for _, call := range faults.Calls() {
					if call.Operation == "thread" {
						threads++
					}
				}
				if threads != 1 {
					t.Fatalf("thread read %d times", threads)
				}
				if batch == nil {
					return
				}
				turn := prompt(t, batch)
				labels := turn["participant_labels"].(map[string]any)
				context := turn["thread_context"].([]any)
				input := turn["unprocessed_messages"].([]any)
				candidates := []any{map[string]any{"person_id": "yuki", "name": "Yuki", "mention": "@yuki",
					"roles": map[string]any{"design": map[string]any{"summary": "Design", "description": "UX"}}}}
				previous := turn["previous_thread_context"].(map[string]any)
				if payloadText(t, batch, "message_id") != "M2" || payloadText(t, batch, "effort") != "high" ||
					!strings.HasSuffix(payloadText(t, batch, "context_cursor"), "M3") ||
					labels["local-aiko"] != "aiko" || labels["local-yuki"] != "yuki" ||
					!reflect.DeepEqual(turn["handoff_candidates"], candidates) ||
					!reflect.DeepEqual(previous["handoffs"], []any{map[string]any{"person_id": "yuki", "text": "prior request"}}) ||
					previous["thread_topic"] != "release" || previous["latest_focus"] != "review" ||
					context[0].(map[string]any)["content"] != "@aiko prior" || input[1].(map[string]any)["content"] != "already finished" {
					t.Fatalf("turn %v %s", turn, batch.Invocation.Payload)
				}
				if _, cached, err := r.store.thread("local", "aiko", "C1", "M1"); err != nil || len(cached) != 3 {
					t.Fatalf("cached %v: %v", cached, err)
				}
			})
		}
	}
}

// Each member subscribed to a message dispatches it for itself, and a
// thread's later input is the same work as its earlier input.
func TestEachMemberDispatchesTheSameEventAndAThreadStaysOneWork(t *testing.T) {
	r := newRoom(t)
	r.say(line("M1", "M1", "@local-aiko @local-yuki first", 1))
	r.receive("aiko", "strict", "M1", "M1")
	r.receive("yuki", "strict", "M1", "M1")
	aiko, _ := r.member("aiko")
	yuki, _ := r.member("yuki")
	first := next(t, aiko, dispatchNow, "C1:M1")
	done(t, aiko, first, dispatchNow)
	other := next(t, yuki, dispatchNow, "C1:M1")
	done(t, yuki, other, dispatchNow)
	if ids, _ := r.queue("yuki"); len(ids) != 0 {
		t.Fatalf("yuki left %v", ids)
	}
	r.add(line("M2", "M1", "second", 2))
	r.receive("aiko", "strict", "M1", "M2")
	later := next(t, aiko, dispatchNow, "C1:M2")
	if first.Invocation.PersonID != "aiko" || other.Invocation.PersonID != "yuki" || later.Invocation.PersonID != "aiko" ||
		later.Invocation.Work.Identity != first.Invocation.Work.Identity ||
		payloadText(t, first, "context_cursor") >= payloadText(t, later, "context_cursor") {
		t.Fatalf("works %v %v %v", first.Invocation.Work, other.Invocation.Work, later.Invocation.Work)
	}
}

// A completed reply records a handoff to each teammate it mentions, and
// to no one outside the team, under the thread's topic and focus; the
// member joins the thread, its effort stays, and the reply is cached.
func TestACompletedReplyRecordsOnlyTeamHandoffsAndKeepsTheThreadState(t *testing.T) {
	r := newRoom(t)
	r.say(line("M1", "M1", "@local-aiko work", 1))
	r.receive("aiko", "strict", "M1", "M1")
	d, _ := r.member("aiko",
		Person{ID: "aiko", Name: "Aiko", Account: "local-aiko"},
		Person{ID: "yuki", Name: "Yuki", Account: "local-yuki", Roles: map[string]any{"design": map[string]any{}}})
	batch := next(t, d, dispatchNow, "C1:M1")
	if err := r.store.saveThread("local", "aiko", "C1", "M1", nil, func(state map[string]any) {
		state["thread_topic"], state["latest_focus"], state["effort"] = "release", "review", "high"
	}); err != nil {
		t.Fatal(err)
	}
	reply := map[string]any{"type": "chat_reply", "payload": map[string]any{"channel_id": "C1", "thread_id": "M1", "message_id": "response",
		"text": "@local-yuki design review @outsider", "occurred_at": "2026-11-05T00:00:05Z"}}
	done(t, d, batch, dispatchNow, reply)
	state, cached, err := r.store.thread("local", "aiko", "C1", "M1")
	if err != nil {
		t.Fatal(err)
	}
	handoffs := []any{map[string]any{"person_id": "yuki", "roles": []any{"design"}, "message_id": "response",
		"text": "@local-yuki design review @outsider", "thread_topic": "release", "latest_focus": "review"}}
	if !reflect.DeepEqual(state["handoffs"], handoffs) || state["effort"] != "high" ||
		!slices.Contains(state["participants"].([]any), any("aiko")) || recordText(cached[len(cached)-1], "message_id") != "response" {
		t.Fatalf("thread %v %v", state, cached)
	}
	if ids, _ := r.queue("aiko"); len(ids) != 0 {
		t.Fatalf("left %v", ids)
	}
}

// The server's attempt limit is the budget a new input keeps from its
// first failure on.
func TestTheServersAttemptLimitIsTheBudgetOfNewInput(t *testing.T) {
	r := newRoom(t)
	r.say(line("M1", "M1", "@local-aiko work", 1))
	r.receive("aiko", "strict", "M1", "M1")
	d, _ := r.member("aiko")
	d.AttemptLimit = 10
	failed(t, d, next(t, d, dispatchNow, "C1:M1"), Failure{Category: "failed"}, dispatchNow)
	if _, rows := r.queue("aiko"); len(rows) != 1 || recordNumber(rows[0]["max_attempts"]) != 10 || recordNumber(rows[0]["attempt_count"]) != 1 {
		t.Fatalf("budget %v", rows)
	}
}

// traced is the trace a dispatcher records: its events with their error
// category, and the events whose input could not be prepared with what
// their trace calls the failure.
type traced struct{ events, failed []string }

func (r *traced) Event(_ string, _ map[string]string, kind string, payload map[string]any) {
	r.events = append(r.events, fmt.Sprint(kind, ":", payload["error_category"]))
}

func (r *traced) Failed(_ string, attributes map[string]string, err error) {
	failure := err.(interface {
		observability.Failure
		observability.FailureDeferral
	})
	r.failed = append(r.failed, fmt.Sprint(attributes["event_id"], ":", failure.ErrorType(), ":", failure.Deferred("event_queue")))
}

// A thread whose input cannot be prepared waits for its retry while the
// others go on. An outage of its history or of the service spends no
// attempt; another failure does, and the last one tells the thread, however
// it went on meanwhile, and gives the head up.
func TestAThreadThatCannotBePreparedWaitsWithoutHoldingUpTheOthers(t *testing.T) {
	r := newRoom(t)
	r.say(line("M1", "M1", "@local-aiko head", 1), line("M2", "M1", "later", 2), line("M3", "M3", "@local-aiko other", 3))
	r.receive("aiko", "strict", "M1", "M1")
	r.receive("aiko", "strict", "M3", "M3")
	d, faults := r.member("aiko")
	trace := &traced{}
	d.Recorder = trace
	waiting := func(category string, attempts int) {
		t.Helper()
		_, rows := r.queue("aiko")
		due, err := time.Parse(time.RFC3339, recordText(rows[0], "next_attempt_at"))
		if len(rows) != 1 || rows[0]["last_error_category"] != category || recordNumber(rows[0]["attempt_count"]) != attempts || err != nil || !due.After(dispatchNow) {
			t.Fatalf("waiting %v", rows)
		}
	}
	faults.Fail("thread", "M1", errors.New("history outage"))
	done(t, d, next(t, d, dispatchNow, "C1:M3"), dispatchNow)
	waiting("provider_unavailable", 0)

	faults.Fail("thread", "M1", nil)
	faults.Fail("identity", "", base.ErrServiceUnavailable)
	later := dispatchNow.Add(time.Hour)
	next(t, d, later, "")
	waiting("provider_unavailable", 0)
	faults.Fail("identity", "", errors.New("identity refused"))
	later = later.Add(time.Hour)
	next(t, d, later, "")
	waiting("failed", 1)
	// A thread the service says is gone spends attempts.
	faults.Fail("identity", "", nil)
	faults.Fail("thread", "M1", base.ErrServiceNotFound)
	later = later.Add(time.Hour)
	next(t, d, later, "")
	waiting("failed", 2)
	if err := d.Store.settle("local", "aiko", "C1", []string{"C1:M1"}, map[string]any{"attempt_count": 4, "next_attempt_at": nil}); err != nil {
		t.Fatal(err)
	}
	next(t, d, later, "")
	if ids, _ := r.queue("aiko"); len(ids) != 0 {
		t.Fatalf("left %v", ids)
	}
	if reasons := r.notices("M1"); !slices.Equal(reasons, []base.WorkflowStatusReason{base.ReasonFailed}) {
		t.Fatalf("notices %v", reasons)
	}
	if !slices.Equal(trace.failed, []string{"C1:M1:ThreadContextUnavailableError:false", "C1:M1:ServiceUnavailable:true",
		"C1:M1:CommandError:false", "C1:M1:ServiceNotFound:false", "C1:M1:ServiceNotFound:false"}) || !slices.Equal(trace.events, []string{
		"chat_dispatch.retry_scheduled:provider_unavailable", "chat_dispatch.retry_scheduled:provider_unavailable",
		"chat_dispatch.retry_scheduled:failed", "chat_dispatch.retry_scheduled:failed", "chat_dispatch.abandoned:failed"}) {
		t.Fatalf("trace %+v", trace)
	}
}

// A last failure the thread cannot be told of for an outage of the chat
// service or of the history the notice is checked against, or while the
// reception is not ready, keeps its head without another run until a retry
// after the outage tells the thread as it would have been at once, unless
// someone else wrote meanwhile; any other failure to tell it gives the head
// up untold.
func TestALastFailureIsToldAfterAnOutageWithoutAnotherRun(t *testing.T) {
	failedOnce, rateLimited := Failure{Category: "failed"}, Failure{Category: "rate_limited", At: "2099-01-01T00:00:00Z", Hint: "later"}
	for _, test := range []struct {
		name, operation, subject string
		fault                    error
		owed, overtaken          bool
		failure                  Failure
	}{
		{"post outage", "post", "C1", base.ErrServiceUnavailable, true, false, failedOnce},
		{"history outage", "thread", "M1", errors.New("history outage"), true, false, failedOnce},
		{"overtaken meanwhile", "thread", "M1", errors.New("history outage"), true, true, failedOnce},
		{"reception not ready", "", "", nil, true, false, failedOnce},
		// It is told after the outage, not when the limit resets.
		{"rate limit", "post", "C1", base.ErrServiceUnavailable, true, false, rateLimited},
		{"runner capacity", "post", "C1", base.ErrServiceUnavailable, true, false, Failure{Category: "failed", Notice: "No runner is large enough."}},
		{"post refused", "post", "C1", base.ErrServiceFailed, false, false, failedOnce},
		{"thread gone", "thread", "M1", base.ErrServiceNotFound, false, false, failedOnce},
	} {
		t.Run(test.name, func(t *testing.T) {
			// lastFailure fails the head's last attempt; fault switches the
			// outage on and off.
			lastFailure := func(faulted bool) (*room, Dispatcher, *traced, string, func(bool)) {
				r := newRoom(t)
				r.say(line("M1", "M1", "@local-aiko head", 1))
				r.receive("aiko", "strict", "M1", "M1")
				d, faults := r.member("aiko")
				ready := true
				d.Ready = func(string) bool { return ready }
				trace := &traced{}
				d.Recorder = trace
				fault := func(on bool) {
					if test.operation == "" {
						ready = !on
					} else if on {
						faults.Fail(test.operation, test.subject, test.fault)
					} else {
						faults.Fail(test.operation, test.subject, nil)
					}
				}
				if err := d.Store.settle("local", "aiko", "C1", []string{"C1:M1"}, map[string]any{"attempt_count": 4, "next_attempt_at": nil}); err != nil {
					t.Fatal(err)
				}
				head := next(t, d, dispatchNow, "C1:M1")
				fault(faulted)
				failed(t, d, head, test.failure, dispatchNow)
				return r, d, trace, head.Invocation.RunID, fault
			}
			at, _, _, atRun, _ := lastFailure(false)
			r, d, trace, run, fault := lastFailure(true)
			var events []string
			if test.failure.Category == "rate_limited" {
				events = append(events, "workflow.rate_limited:<nil>")
			}
			// The same notice, under the run that failed.
			var told []string
			for _, notice := range at.told("M1") {
				told = append(told, strings.ReplaceAll(notice, atRun, run))
			}
			if test.owed {
				waiting := func() {
					t.Helper()
					if _, rows := r.queue("aiko"); len(rows) != 1 || rows[0]["notice_owed"] == nil || recordNumber(rows[0]["attempt_count"]) != 5 ||
						len(r.told("M1")) != 0 || !slices.Equal(trace.events, events) {
						t.Fatalf("waiting %v %v %v", rows, r.told("M1"), trace.events)
					}
				}
				waiting()
				// It waits out its backoff, and through another outage.
				next(t, d, dispatchNow.Add(time.Minute), "")
				waiting()
				next(t, d, dispatchNow.Add(time.Hour), "")
				waiting()
				fault(false)
				if test.overtaken {
					r.add(line("M2", "M1", "never mind, done", 2))
					told = nil
				}
				next(t, d, dispatchNow.Add(2*time.Hour), "")
			} else {
				told = nil
			}
			if ids, _ := r.queue("aiko"); len(ids) != 0 {
				t.Fatalf("left %v", ids)
			}
			events = append(events, "chat_dispatch.abandoned:"+test.failure.Category)
			if got := r.told("M1"); len(told) != 1 && test.owed && !test.overtaken || !slices.Equal(got, told) || !slices.Equal(trace.events, events) {
				t.Fatalf("told %q, want %q; trace %v", got, told, trace.events)
			}
		})
	}
}

// A retell the worker's stop interrupts leaves the notice owed.
func TestAnInterruptedRetellLeavesTheNoticeOwed(t *testing.T) {
	r := newRoom(t)
	r.say(line("M1", "M1", "@local-aiko head", 1))
	r.receive("aiko", "strict", "M1", "M1")
	d, faults := r.member("aiko")
	if err := d.Store.settle("local", "aiko", "C1", []string{"C1:M1"}, map[string]any{"attempt_count": 4, "next_attempt_at": nil}); err != nil {
		t.Fatal(err)
	}
	head := next(t, d, dispatchNow, "C1:M1")
	faults.Fail("post", "C1", base.ErrServiceUnavailable)
	failed(t, d, head, Failure{Category: "failed"}, dispatchNow)
	faults.Fail("post", "C1", nil)
	ctx, stop := context.WithCancel(t.Context())
	entered, release := faults.Hold("post")
	defer release()
	go func() { <-entered; stop() }()
	_, _ = d.Next(ctx, dispatchNow.Add(time.Hour))
	if _, rows := r.queue("aiko"); len(rows) != 1 || rows[0]["notice_owed"] == nil || len(r.notices("M1")) != 0 {
		t.Fatalf("after the stop %v %v", rows, r.notices("M1"))
	}
}

// A head that has spent its attempts with no notice owed, as a run the
// previous build stopped in the middle of its last attempt leaves it, is
// run once more.
func TestAHeadThatSpentItsAttemptsWithoutAnOwedNoticeRunsAgain(t *testing.T) {
	r := newRoom(t)
	r.say(line("M1", "M1", "@local-aiko head", 1))
	r.receive("aiko", "strict", "M1", "M1")
	d, _ := r.member("aiko")
	if err := d.Store.settle("local", "aiko", "C1", []string{"C1:M1"}, map[string]any{"attempt_count": 5, "max_attempts": 5, "next_attempt_at": nil}); err != nil {
		t.Fatal(err)
	}
	done(t, d, next(t, d, dispatchNow, "C1:M1"), dispatchNow)
	if ids, _ := r.queue("aiko"); len(ids) != 0 || len(r.notices("M1")) != 0 {
		t.Fatalf("left %v, notices %v", ids, r.notices("M1"))
	}
}

// The guest checks the thread against the window its run was given: the
// last 100 messages before the head and every one from it on, in order.
func TestARunIsGivenTheLastHundredEarlierMessagesOfALongThreadInOrder(t *testing.T) {
	r := newRoom(t)
	var lines []map[string]any
	for i := range 105 {
		row := line(fmt.Sprintf("E%03d", i), "E000", "earlier", 0)
		row["occurred_at"] = fmt.Sprintf("2026-11-05T00:%02d:%02dZ", i/60, i%60)
		lines = append(lines, row)
	}
	head := line("H", "E000", "@local-aiko head", 0)
	head["occurred_at"] = "2026-11-05T00:02:00Z"
	r.say(append(lines, head)...)
	r.receive("aiko", "strict", "E000", "H")
	d, _ := r.member("aiko")
	var ids []string
	for _, raw := range prompt(t, next(t, d, dispatchNow, "C1:H"))["source_snapshot"].([]any) {
		ids = append(ids, recordText(raw.(map[string]any), "message_id"))
	}
	want := []string{}
	for i := 5; i < 105; i++ {
		want = append(want, fmt.Sprintf("E%03d", i))
	}
	if !slices.Equal(ids, append(want, "H")) {
		t.Fatalf("snapshot %v", ids)
	}
}
