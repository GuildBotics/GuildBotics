package member

import (
	"slices"
	"testing"

	"guildbotics/go/internal/observability"
)

func TestCompletedChatEventsRequireAnActionAfterTheLatestBatch(t *testing.T) {
	item := func(kind string, ids ...any) any {
		return map[string]any{"type": kind, "payload": map[string]any{"event_ids": ids}}
	}
	evidence := []any{
		item("chat_batch", "old"), item("chat_updates", "old-update"), item("chat_reply"),
		item("chat_batch", "current"), item("chat_updates", "received", "received"), item("pr_comment"),
		item("chat_updates", "later"),
	}
	if got := CompletedChatEvents(evidence, observability.Done); !slices.Equal(got, []string{"current", "received"}) {
		t.Fatal(got)
	}
	if got := CompletedChatEvents(evidence, observability.Blocked); !slices.Equal(got, []string{"current"}) {
		t.Fatal(got)
	}
}

func TestWorkEvidenceNamesEachPullRequestOnce(t *testing.T) {
	target := func(kind, url string) map[string]any { return map[string]any{"kind": kind, "url": url} }
	items := []any{
		map[string]any{"type": "pr_comment", "payload": map[string]any{"target": target("pull_request", "a")}},
		map[string]any{"type": "ticket_comment", "payload": map[string]any{"target": target("ticket", "ticket")}},
		map[string]any{"type": "git_push", "payload": map[string]any{"pull_requests": []any{target("pull_request", "a"), target("pull_request", "b")}}},
		map[string]any{"type": "checks_awaited", "payload": map[string]any{"target": target("pull_request", "c")}},
	}
	if got := evidenceURLs(items); !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Fatal(got)
	}
}
