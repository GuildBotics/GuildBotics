package observability

// Assistant streams are collapsed as the Python version collapses them.

import "testing"

// dgWantCollapsed fails unless each case's raw records collapse to its
// expected ones.
func dgWantCollapsed(t *testing.T, cases []any, raw func(any) any, name func(any) any) {
	t.Helper()
	for _, c := range cases {
		records, _ := asArray(raw(c))
		expected, _ := asArray(get(c, "expected"))
		dgWant(t, collapse(records), expected, name(c))
	}
}

// Every frozen stream case keeps its partial text, caps it, keeps span
// boundaries and merges runs of reasoning.
func TestEveryFrozenStreamCasePreservesPartialCapsSpanBoundariesAndReasoningRuns(t *testing.T) {
	cases, _ := asArray(dgFixture(t, "activity-streams"))
	if len(cases) != 13 {
		t.Fatalf("cases %d", len(cases))
	}
	dgWantCollapsed(t, cases, func(c any) any { return get(c, "arguments", "records") },
		func(c any) any { return get(c, "test") })
}

// Completed, interrupted and thinking streams collapse as in the Python
// version.
func TestCompletedInterruptedAndThinkingStreamsMatchPython(t *testing.T) {
	cases, _ := asArray(get(dgFixture(t, "shared-records"), "streams"))
	dgWantCollapsed(t, cases, func(c any) any { return get(c, "raw") }, func(any) any { return "" })
}
