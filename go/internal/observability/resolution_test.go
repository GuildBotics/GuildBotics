package observability

// How a trace's status and title are resolved from its records.

import (
	"strings"
	"testing"
)

func dgTypeEvent(name string) any {
	return map[string]any{"kind": "event", "type": name}
}

func dgStatus(records ...any) string {
	var fold TraceStatus
	for _, r := range records {
		fold.Add(r)
	}
	return fold.Resolve()
}

func dgStatusOf(names ...string) string {
	records := make([]any, len(names))
	for i, name := range names {
		records[i] = dgTypeEvent(name)
	}
	return dgStatus(records...)
}

func dgWantText(t *testing.T, got, want string, context ...any) {
	t.Helper()
	if got != want {
		t.Fatalf("%v: got %q, want %q", context, got, want)
	}
}

// Only an event that ends the whole trace can make it succeed; a failure
// anywhere fails it.
func TestOnlyWholeTraceCompletionCanSucceed(t *testing.T) {
	dgWantText(t, dgStatus(), "info")
	for _, completed := range []string{
		"command.finished", "member.command.finished", "system.finished",
		"diagnostics.completed", "verify.completed", "review_limit.finished",
	} {
		dgWantText(t, dgStatusOf(completed), "success", completed)
		dgWantText(t, dgStatusOf("provider.failed", completed), "failed", completed)
		dgWantText(t, dgStatusOf(completed, "provider.failed"), "failed", completed)
	}
	for _, child := range []string{"span.finished", "agent.finished", "provider.started"} {
		dgWantText(t, dgStatusOf(child), "running", child)
	}
	dgWantText(t, dgStatus(map[string]any{"kind": "io", "type": "command.finished"}), "info")
	dgWantText(t, dgStatus(map[string]any{"kind": "log", "level": "critical"}, dgTypeEvent("command.finished")), "failed")
}

// Workflow evidence and chat dispatch outcomes take precedence over the
// lifecycle, in an explicit order.
func TestWorkflowEvidenceAndDispatchHaveExplicitPrecedence(t *testing.T) {
	for _, c := range []struct {
		events []string
		want   string
	}{
		{[]string{"command.started", "span.finished", "workflow.completion_missing", "chat_dispatch.retry_scheduled"}, "retry_scheduled"},
		{[]string{"command.started", "span.finished", "workflow.completion_missing"}, "incomplete"},
		{[]string{"span.finished", "chat_dispatch.abandoned"}, "abandoned"},
		{[]string{"span.finished", "workflow.completion_missing", "workflow.completed"}, "success"},
		{[]string{"cli_agent.failed", "workflow.completed"}, "success"},
	} {
		dgWantText(t, dgStatusOf(c.events...), c.want, c.events)
	}
	ranked := [][2]string{
		{"chat_dispatch.abandoned", "abandoned"},
		{"workflow.rate_limited", "rate_limited"},
		{"chat_dispatch.retry_scheduled", "retry_scheduled"},
		{"workflow.completion_missing", "incomplete"},
		{"command.deferred", "info"},
		{"provider.failed", "failed"},
	}
	for i, strong := range ranked {
		for _, weak := range ranked[i+1:] {
			if strings.HasPrefix(strong[0], "chat_dispatch.") && strings.HasPrefix(weak[0], "chat_dispatch.") {
				continue
			}
			dgWantText(t, dgStatusOf(strong[0], weak[0]), strong[1], strong[0], weak[0])
			dgWantText(t, dgStatusOf(weak[0], strong[0]), strong[1], weak[0], strong[0])
		}
	}
	dgWantText(t, dgStatusOf("provider.failed", "workflow.completed"), "success")
	awaiting := map[string]any{"kind": "event", "type": "workflow.completed", "payload": map[string]any{"status": "awaiting_checks"}}
	dgWantText(t, dgStatus(awaiting), "awaiting_checks")
	for lifecycle, want := range map[string]string{
		"running": "running", "succeeded": "success", "success": "success", "cancelled": "failed",
		"interrupted": "failed", "failed": "failed", "result_unknown": "info", "deferred": "info", "unknown": "info",
	} {
		var fold TraceStatus
		fold.Observe(lifecycle)
		dgWantText(t, fold.Resolve(), want, lifecycle)
	}
}

func dgRecordsOf(t *testing.T, texts ...string) []any {
	t.Helper()
	records := make([]any, len(texts))
	for i, text := range texts {
		records[i] = dgParse(t, text)
	}
	return records
}

func dgAttributes(t *testing.T, text string) map[string]any {
	t.Helper()
	return dgParse(t, text).(map[string]any)
}

func dgNoSummary() string { return "" }

// dgNoTrigger fails the test: the title is decided before a chat trigger.
func dgNoTrigger(t *testing.T) func(string) string {
	return func(string) string {
		t.Fatal("the chat trigger was formatted")
		return ""
	}
}

// A title follows the candidates' order, and skips the payload titles of
// records that only read their target.
func TestTitlesFollowCandidateOrderAndSkipReadOnlyPayloads(t *testing.T) {
	records := dgRecordsOf(t, `{"attributes":{"target.title":"first","target.label":"first"}}`,
		`{"attributes":{"target.title":"later","target.label":"later"}}`)
	lazy := func() string {
		t.Fatal("the summary was looked up")
		return ""
	}
	dgWantText(t, ResolveTraceTitle(records, FirstSeenAttributes(records), "c", "w", "id", lazy, dgNoTrigger(t)), "first")
	choices := dgRecordsOf(t,
		`{"attributes":{"memory.action":"recall"},"payload":{"title":"read"}}`,
		`{"attributes":{"target.action":"inspected"},"payload":{"title":"inspected"}}`,
		`{"payload":{"title":"written","fields":{"prompt":"prompt","brain":"brain","cli_agent":"agent"}}}`,
		`{"type":"fallback event"}`)
	for _, c := range []struct{ attrs, summary, want string }{
		{`{}`, "\n summary\nrest", "summary"},
		{`{"memory.title":"memory"}`, "", "memory"},
		{`{"target.label":"#1"}`, "", "written"},
	} {
		summary := func() string { return c.summary }
		dgWantText(t, ResolveTraceTitle(choices, dgAttributes(t, c.attrs), "c", "w", "id", summary, dgNoTrigger(t)), c.want, c.attrs)
	}
	pr := dgAttributes(t, `{"target.kind":"pull_request","target.label":"!2"}`)
	dgWantText(t, ResolveTraceTitle(nil, pr, "", "", "id", dgNoSummary, dgNoTrigger(t)), "PR !2")
	chat := dgAttributes(t, `{"chat.provider":"slack"}`)
	trigger := func(string) string { return "localized trigger" }
	dgWantText(t, ResolveTraceTitle(choices[2:], chat, "", "", "id", dgNoSummary, trigger), "written")
	dgWantText(t, ResolveTraceTitle(nil, chat, "", "", "id", dgNoSummary, trigger), "localized trigger")
	for _, c := range []struct {
		records       []any
		command, flow string
		want          string
	}{
		{choices[2:], "c", "w", "written"},
		{choices[3:], "c", "w", "w"},
		{choices[3:], "c", "", "c"},
		{choices[3:], "", "", "fallback event"},
		{choices[0:0], "", "", "id"},
	} {
		got := ResolveTraceTitle(c.records, map[string]any{}, c.command, c.flow, "id", dgNoSummary, dgNoTrigger(t))
		dgWantText(t, got, c.want, c.command, c.flow)
	}
}

// The title's fields fall through in order: prompt, brain, agent, then the
// message, and a memory document's id.
func TestTitleFieldsFallThroughInOrder(t *testing.T) {
	record := dgAttributes(t, `{"payload":{"fields":{"prompt":"prompt","brain":"brain","cli_agent":"agent"}},"message":"message"}`)
	fields := get(record, "payload", "fields").(map[string]any)
	for _, c := range [][2]string{{"prompt", "prompt"}, {"brain", "brain"}, {"cli_agent", "agent"}} {
		got := ResolveTraceTitle([]any{record}, map[string]any{}, "", "", "id", dgNoSummary, dgNoTrigger(t))
		dgWantText(t, got, c[1], c[0])
		delete(fields, c[0])
	}
	dgWantText(t, ResolveTraceTitle([]any{record}, map[string]any{}, "", "", "id", dgNoSummary, dgNoTrigger(t)), "message")
	doc := dgAttributes(t, `{"memory.doc_id":"doc"}`)
	dgWantText(t, ResolveTraceTitle(nil, doc, "", "", "id", dgNoSummary, dgNoTrigger(t)), "doc")
}

// The reader resolves a trace's status from its workflow evidence and its
// title from its earliest target, whatever order they were appended in.
func TestReaderUsesWorkflowEvidenceAndEarliestTargetDespiteAppendOrder(t *testing.T) {
	store := dgOpen(t.TempDir())
	for _, text := range []string{
		`{"kind":"event","type":"target.recorded","trace_id":"t","timestamp":"2026-11-03T10:00:02Z","attributes":{"target.title":"later","target.label":"later"}}`,
		`{"kind":"event","type":"target.recorded","trace_id":"t","timestamp":"2026-11-03T10:00:01Z","attributes":{"target.title":"first","target.label":"first"}}`,
		`{"kind":"event","type":"workflow.completed","trace_id":"t","timestamp":"2026-11-03T10:00:03Z","payload":{"status":"awaiting_checks"}}`,
	} {
		store.Record(dgAttributes(t, text))
	}
	traces := dgTraces(t, store, nil, nil, nil, nil, nil, 100)
	dgWant(t, get(traces[0], "status"), "awaiting_checks")
	dgWant(t, get(traces[0], "title"), "first")
	detail := dgDetail(t, store, "t")
	dgWant(t, get(detail, "summary", "title"), "first")
	dgWant(t, get(detail, "summary", "attributes", "target.label"), "first")
	key := "target.label"
	if n := len(dgTraces(t, store, nil, nil, nil, &key, new("first"), 100)); n != 1 {
		t.Fatalf("first: %d", n)
	}
	if n := len(dgTraces(t, store, nil, nil, nil, &key, new("later"), 100)); n != 0 {
		t.Fatalf("later: %d", n)
	}
}
