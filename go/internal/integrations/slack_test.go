package integrations_test

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"maps"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/integrations"
	"guildbotics/go/internal/integrations/slacktest"
)

func ok(members map[string]any) map[string]any {
	answer := map[string]any{"ok": true}
	maps.Copy(answer, members)
	return answer
}

func refusal(code string) map[string]any { return map[string]any{"ok": false, "error": code} }

func status(t *testing.T) base.WorkflowStatus {
	t.Helper()
	status, found := base.WorkflowStatusFromPayload(
		jsontext.Value(`{"kind":"workflow_error","reason":"failed","person_id":"alice","run_id":"r1"}`))
	if !found {
		t.Fatal("the status was not read")
	}
	return status
}

const metadata = `{"event_type":"guildbotics.workflow_status","event_payload":{"reason":"failed","person_id":"alice","run_id":"r1","kind":"workflow_error","routing":"suppress"}}`

// The calls carry the bot token and the fields Slack reads: an inclusive
// window in seconds and microseconds, cursors, the thread, the status as
// metadata, and each reaction's emoji. A reaction already there is no
// failure.
func TestWebRequestsAndMetadata(t *testing.T) {
	t.Parallel()
	double := slacktest.New(t)
	double.Reply("conversations.history", 200, ok(map[string]any{
		"messages":          []any{map[string]any{"ts": "1.0", "latest_reply": "2.000001"}, map[string]any{"ts": "2.000001", "thread_ts": "1.0", "user": "U1", "text": "<@U2> <@U2|name>"}},
		"response_metadata": map[string]any{"next_cursor": "next"}}))
	double.Reply("conversations.replies", 200, ok(map[string]any{"messages": []any{}}))
	double.Reply("chat.postMessage", 200, ok(map[string]any{"ts": "3.000001"}))
	double.Reply("reactions.add", 200, refusal("already_reacted"))
	chat := slackChat(t, double)

	page, err := chat.ListChannelEvents(t.Context(), "C1", integrations.ChannelEventsQuery{Cursor: "first",
		Since: time.Unix(1, 1000), Until: time.Unix(9, 0), Limit: 10})
	if err != nil || page.Cursor != "next" || len(page.Events) != 2 || !page.Events[0].LatestReply.Equal(time.Unix(2, 1000)) || !slices.Equal(page.Events[1].Mentions, []string{"U2"}) ||
		!page.Events[1].IsThreadReply {
		t.Fatalf("history %+v, %v", page, err)
	}
	if _, err := chat.ListThreadEvents(t.Context(), "C1", "1.0", "page2", 2); err != nil {
		t.Fatal(err)
	}
	status := status(t)
	body := strings.Repeat("画", 3001)
	posted, err := chat.PostMessage(t.Context(), "C1", body, "1.0", integrations.ChatPostOptions{Status: &status})
	if err != nil || posted.ThreadID != "1.0" || posted.OccurredAt.Nanosecond() != 1000 {
		t.Fatalf("post %+v, %v", posted, err)
	}
	for _, reaction := range []base.SemanticReaction{base.ReactionAck, base.ReactionAgree, base.ReactionCelebrate, base.ReactionSupport} {
		if err := chat.AddReaction(t.Context(), "C1", "3.000001", reaction); err != nil {
			t.Errorf("%s: %v", reaction, err)
		}
	}

	calls := double.Calls()
	history := calls[0].Form
	for name, want := range map[string]string{"channel": "C1", "cursor": "first", "limit": "10", "oldest": "1.000001",
		"latest": "9.000000", "inclusive": "true", "include_all_metadata": "true"} {
		if got := history.Get(name); got != want {
			t.Errorf("history %s=%q, want %q", name, got, want)
		}
	}
	if got := calls[1].Form; got.Get("cursor") != "page2" || got.Get("ts") != "1.0" || got.Get("limit") != "2" {
		t.Errorf("replies %v", got)
	}
	if got := calls[2].Form; got.Get("thread_ts") != "1.0" || got.Get("metadata") != metadata || got.Get("text") != body {
		t.Errorf("post %v", got)
	}
	var names []string
	for _, call := range calls {
		if call.Authorization != "Bearer synthetic-bot" {
			t.Errorf("%s with %q", call.Method, call.Authorization)
		}
		if call.Method == "reactions.add" {
			names = append(names, call.Form.Get("name"))
		}
	}
	if !slices.Equal(names, []string{"white_check_mark", "thumbsup", "tada", "heart"}) {
		t.Errorf("reactions %v", names)
	}
}

// A channel is found on a later page and then from the cache; a name of
// nothing is none without a call; a cursor that comes back is invalid.
func TestChannelPaginationCacheAbsenceAndRepeatedCursor(t *testing.T) {
	t.Parallel()
	double := slacktest.New(t)
	repeated := ok(map[string]any{"channels": []any{}, "response_metadata": map[string]any{"next_cursor": "same"}})
	for _, answer := range []map[string]any{
		ok(map[string]any{"channels": []any{}, "response_metadata": map[string]any{"next_cursor": "two"}}),
		ok(map[string]any{"channels": []any{map[string]any{"id": "C1", "name": "dev", "name_normalized": "dev-normalized"}}}),
		ok(map[string]any{"channels": []any{}}),
		repeated,
		repeated,
	} {
		double.Reply("conversations.list", 200, answer)
	}
	chat := slackChat(t, double)
	for _, name := range []string{" #dev-normalized ", "dev-normalized"} {
		if id, found, err := chat.ResolveChannelID(t.Context(), name); id != "C1" || !found || err != nil {
			t.Errorf("%q: %q %v %v", name, id, found, err)
		}
	}
	for _, name := range []string{" # ", "missing"} {
		if id, found, err := chat.ResolveChannelID(t.Context(), name); found || err != nil {
			t.Errorf("%q: %q %v %v", name, id, found, err)
		}
	}
	if _, _, err := chat.ResolveChannelID(t.Context(), "missing"); !errors.Is(err, base.ErrServiceInvalidResult) {
		t.Errorf("repeated cursor: %v", err)
	}
	if calls := double.Calls(); len(calls) != 5 || calls[1].Form.Get("cursor") != "two" {
		t.Errorf("calls %+v", calls)
	}
}

// An answer is taken whole or not at all: one bad item invalidates the page.
// Slack's refusals map to not found or failed, and only a call that never
// reached Slack is unavailable.
// Only an outage hides who a member is: one whose login does not work has no
// account, and holds up nobody.
func TestAMembersAccountIsUnknownOnlyInAnOutage(t *testing.T) {
	t.Parallel()
	double := slacktest.New(t)
	factory := slackFactory(t, double, map[string]string{"ALICE_SLACK_BOT_TOKEN": "synthetic-bot"})
	person := map[string]any{"person_id": "alice", "person_type": "agent", "is_active": true}
	double.Reply("auth.test", 503, nil)
	if account, err := factory.ChatAccount(t.Context(), person, true); account != "" || err == nil {
		t.Errorf("in an outage: %q, %v", account, err)
	}
	double.Reply("auth.test", 200, map[string]any{"ok": false, "error": "invalid_auth"})
	if account, err := factory.ChatAccount(t.Context(), person, true); account != "" || err != nil {
		t.Errorf("without a login: %q, %v", account, err)
	}
}

func TestStrictAnswersAndErrorTaxonomy(t *testing.T) {
	t.Parallel()
	double := slacktest.New(t)
	chat := slackChat(t, double)
	for _, bad := range []map[string]any{
		{},
		{"messages": nil},
		{"messages": []any{1}},
		{"messages": []any{map[string]any{"ts": "1.0"}, map[string]any{"ts": "bad"}}},
		{"messages": []any{}, "response_metadata": []any{}},
	} {
		double.Reply("conversations.history", 200, ok(bad))
		if _, err := chat.ListChannelEvents(t.Context(), "C", integrations.ChannelEventsQuery{Limit: 100}); !errors.Is(err, base.ErrServiceInvalidResult) {
			t.Errorf("history %v: %v", bad, err)
		}
	}
	for _, bad := range []any{nil, 42, ""} {
		double.Reply("auth.test", 200, ok(map[string]any{"user_id": bad}))
		if _, err := chat.BotIdentity(t.Context()); !errors.Is(err, base.ErrServiceInvalidResult) {
			t.Errorf("user_id %v: %v", bad, err)
		}
	}
	for _, bad := range []any{nil, 42, "bad", ""} {
		double.Reply("chat.postMessage", 200, ok(map[string]any{"ts": bad}))
		if _, err := chat.PostMessage(t.Context(), "C", "x", "", integrations.ChatPostOptions{}); !errors.Is(err, base.ErrServiceInvalidResult) {
			t.Errorf("ts %v: %v", bad, err)
		}
	}
	double.Reply("conversations.replies", 200, refusal("thread_not_found"))
	if _, err := chat.ListThreadEvents(t.Context(), "C", "1", "", 100); !errors.Is(err, base.ErrServiceNotFound) {
		t.Errorf("missing thread: %v", err)
	}
	double.Reply("reactions.add", 200, refusal("not_in_channel"))
	if err := chat.AddReaction(t.Context(), "C", "1", base.ReactionAck); !errors.Is(err, base.ErrServiceFailed) {
		t.Errorf("not in channel: %v", err)
	}
	double.Reply("conversations.list", 200, ok(map[string]any{"channels": nil}))
	if _, _, err := chat.ResolveChannelID(t.Context(), "x"); !errors.Is(err, base.ErrServiceInvalidResult) {
		t.Errorf("channels null: %v", err)
	}

	double.Reply("auth.test", http.StatusBadGateway, nil)
	if _, err := chat.BotIdentity(t.Context()); serviceError(t, err).IsUnavailable() {
		t.Errorf("a refusal over HTTP is unavailable: %v", err)
	}
	double.Reply("auth.test", http.StatusOK, nil)
	_, err := chat.BotIdentity(t.Context())
	decode := serviceError(t, err)
	if decode.Key() != base.ResponseDecodeKey || decode.Args()["source"] != "Slack auth.test" ||
		!strings.Contains(decode.Args()["reason"], "Unexpected end") {
		t.Errorf("Slack response decode failure: %v %v", err, decode.Args())
	}
	store := secretStore(t, t.TempDir(), &memoryKeychain{})
	if err := store.Set("ALICE_SLACK_BOT_TOKEN", "synthetic-bot"); err != nil {
		t.Fatal(err)
	}
	unreachable, err := integrations.NewFactory(integrations.Config{PersonID: "alice", ChatProvider: "slack",
		SlackBaseURL: slacktest.Base, Transport: &http.Transport{
			DialContext: func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("refused") },
		}}, store).ChatService()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := unreachable.BotIdentity(t.Context()); !errors.Is(err, base.ErrServiceUnavailable) {
		t.Errorf("unreachable: %v", err)
	}
}

// Mentions, labels and permalinks are read and written without a call.
func TestParticipantMentionsAndPermalinks(t *testing.T) {
	t.Parallel()
	chat := slackChat(t, slacktest.New(t))
	if got := chat.MentionedUserIDs("<@U1> <@U2|name> <@U1>"); !slices.Equal(got, []string{"U1", "U2"}) {
		t.Errorf("mentions %v", got)
	}
	labels := map[string]string{"U1": "person-one", "U2": "agent_2", "U3": "PERSON-ONE"}
	if got := chat.NormalizeParticipantText("<@U1|name> <@U9>", labels); got != "@person-one @participant" {
		t.Errorf("normalized %q", got)
	}
	if got := chat.RenderParticipantText("@person-one @agent_2 @unknown", labels); got != "<@U3> agent_2 @unknown" {
		t.Errorf("rendered %q", got)
	}
	ref, err := chat.ParseMessageURL("https://team.slack.com/archives/C1/p1234567000001?thread_ts=1.0")
	if err != nil || ref != (integrations.ChatMessageRef{ChannelID: "C1", MessageID: "1234567.000001", ThreadID: "1.0"}) {
		t.Errorf("permalink %+v, %v", ref, err)
	}
	for _, link := range []string{"https://team.slack.com/x/C1/p1234567000001", "https://team.slack.com/archives/C1/pabc", "bad"} {
		if _, err := chat.ParseMessageURL(link); !errors.Is(err, base.ErrServiceNotFound) {
			t.Errorf("%q: %v", link, err)
		}
	}
	for _, link := range []string{"/archives/C/p1000001", "slack.example/archives/C/p1000001"} {
		if ref, err := chat.ParseMessageURL(link); err != nil || ref.MessageID != "1.000001" || ref.ThreadID != "1.000001" {
			t.Errorf("%q: %+v, %v", link, ref, err)
		}
	}
}

// history answers the messages and returns the page read.
func history(t *testing.T, double *slacktest.Double, chat integrations.ChatService, messages ...any) (integrations.ChatEventPage, error) {
	t.Helper()
	double.Reply("conversations.history", 200, ok(map[string]any{"messages": messages}))
	return chat.ListChannelEvents(t.Context(), "C", integrations.ChannelEventsQuery{Limit: 100})
}

// Timestamps keep their microseconds, negative seconds included; only the
// subtypes of a conversation are events, and a status is read only from
// its own kind of metadata.
func TestTimestampEventSubtypesAndStatus(t *testing.T) {
	t.Parallel()
	double := slacktest.New(t)
	chat := slackChat(t, double)
	for _, ts := range []string{"1.000001", "1783154640.123456", "-1.123456", "0.000000"} {
		page, err := history(t, double, chat, map[string]any{"ts": ts})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := chat.ListChannelEvents(t.Context(), "C", integrations.ChannelEventsQuery{
			Since: page.Events[0].OccurredAt, Limit: 100}); err != nil {
			t.Fatal(err)
		}
		if calls := double.Calls(); calls[len(calls)-1].Form.Get("oldest") != ts {
			t.Errorf("%s came back as %s", ts, calls[len(calls)-1].Form.Get("oldest"))
		}
	}
	metadataValue, _ := base.ParseJSON([]byte(metadata))
	status := status(t)
	for _, subtype := range []string{"", "bot_message", "file_share", "me_message", "thread_broadcast"} {
		page, err := history(t, double, chat, map[string]any{"ts": "2.0", "thread_ts": "1.0", "subtype": subtype, "metadata": metadataValue})
		if err != nil || len(page.Events) != 1 {
			t.Fatalf("%q: %+v, %v", subtype, page, err)
		}
		event := page.Events[0]
		if !event.IsThreadReply || event.Status == nil || string(event.Status.Payload()) != string(status.Payload()) ||
			event.IsBotMessage != (subtype == "bot_message") {
			t.Errorf("%q: %+v", subtype, event)
		}
	}
	for _, subtype := range []string{"channel_join", "message_changed", "message_deleted"} {
		if page, err := history(t, double, chat, map[string]any{"subtype": subtype}); err != nil || len(page.Events) != 0 {
			t.Errorf("%q: %+v, %v", subtype, page, err)
		}
	}
	for _, ts := range []string{"", "bad", "1.bad"} {
		if _, err := history(t, double, chat, map[string]any{"ts": ts}); !errors.Is(err, base.ErrServiceInvalidResult) {
			t.Errorf("ts %q: %v", ts, err)
		}
	}
	page, err := history(t, double, chat, map[string]any{"ts": "1.0", "metadata": map[string]any{"event_type": "other"}})
	if err != nil || page.Events[0].Status != nil {
		t.Errorf("other metadata: %+v, %v", page, err)
	}
}

// Only Slack's known authentication codes name the token that failed; an
// answer that is not ok is a failure, and one that is not an object an
// invalid result. A bot's message has no author.
func TestSlackAnswerErrorClassification(t *testing.T) {
	t.Parallel()
	double := slacktest.New(t)
	chat := slackChat(t, double)
	for _, code := range []string{"invalid_auth", "not_authed", "token_revoked", "token_expired", "account_inactive",
		"no_permission", "not_allowed_token_type"} {
		double.Reply("auth.test", 200, refusal(code))
		checks, err := chat.CheckCredentials(t.Context())
		if err != nil || checks[0].Error != "integrations.slack.chat_service.authentication_failed" ||
			!maps.Equal(checks[0].ErrorArgs, map[string]string{"member": "alice", "code": code, "name": "ALICE_SLACK_BOT_TOKEN"}) {
			t.Errorf("%s: %+v, %v", code, checks, err)
		}
	}
	for _, answer := range []any{map[string]any{}, map[string]any{"ok": false}, refusal("unknown_code")} {
		double.Reply("auth.test", 200, answer)
		if _, err := chat.BotIdentity(t.Context()); !errors.Is(err, base.ErrServiceFailed) {
			t.Errorf("%v: %v", answer, err)
		}
	}
	for _, answer := range []any{jsontext.Value("null"), []any{}, "invalid JSON shape"} {
		double.Reply("auth.test", 200, answer)
		if _, err := chat.BotIdentity(t.Context()); !errors.Is(err, base.ErrServiceInvalidResult) {
			t.Errorf("%v: %v", answer, err)
		}
	}
	page, err := history(t, double, chat, map[string]any{"ts": "1.0", "bot_id": "B1", "text": ""})
	if err != nil || page.Events[0].ThreadID != "1.0" || page.Events[0].IsThreadReply || !page.Events[0].IsBotMessage ||
		page.Events[0].AuthorID != "" || page.Events[0].Status != nil {
		t.Errorf("bot message: %+v, %v", page, err)
	}
	for _, metadata := range []any{
		nil,
		"not a mapping",
		map[string]any{"event_type": "other", "event_payload": map[string]any{"kind": "workflow_error"}},
		map[string]any{"event_type": "guildbotics.workflow_status", "event_payload": "bad"},
		map[string]any{"event_type": "guildbotics.workflow_status", "event_payload": map[string]any{"kind": "other", "reason": "failed", "person_id": "a"}},
		map[string]any{"event_type": "guildbotics.workflow_status", "event_payload": map[string]any{"kind": "workflow_error", "reason": "unknown"}},
	} {
		page, err := history(t, double, chat, map[string]any{"ts": "1.0", "metadata": metadata})
		if err != nil || page.Events[0].Status != nil {
			t.Errorf("metadata %v: %+v, %v", metadata, page, err)
		}
	}
}

// A credential check names only the codes known safe: a rate limit keeps
// its code, other failures none, and an unknown code is never shown.
func TestCredentialChecksKeepOnlyKnownCodes(t *testing.T) {
	t.Parallel()
	double := slacktest.New(t)
	double.Reply("auth.test", 200, refusal("ratelimited"))
	double.Reply("apps.connections.open", http.StatusBadGateway, nil)
	double.Reply("auth.test", 200, refusal("synthetic_private_secret"))
	chat := slackChat(t, double)
	checks, err := chat.CheckCredentials(t.Context())
	if err != nil || checks[0].Error != "integrations.slack.chat_service.api_failed" ||
		!maps.Equal(checks[0].ErrorArgs, map[string]string{"code": "ratelimited"}) ||
		checks[1].Error != "integrations.slack.chat_service.request_failed" || len(checks[1].ErrorArgs) != 0 {
		t.Errorf("checks %+v, %v", checks, err)
	}
	checks, err = chat.CheckCredentials(t.Context())
	if err != nil || checks[0].Status != integrations.CredentialFailed || checks[1].Status != integrations.CredentialOK {
		t.Errorf("checks %+v, %v", checks, err)
	}
	if shown := strings.Join([]string{checks[0].Error, checks[0].ErrorArgs["code"]}, " "); strings.Contains(shown, "synthetic_private_secret") {
		t.Errorf("the check shows %q", shown)
	}
}
