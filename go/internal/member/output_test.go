package member

import (
	"strings"
	"testing"
)

func TestMarkdownKeepsReadableSectionsAndLogFences(t *testing.T) {
	value := map[string]any{
		"communication_style": map[string]any{"comments": "clear", "machine_outputs": "valid"},
		"capabilities":        "### Rules\nkeep context",
		"failed_logs": []any{map[string]any{"name": "test", "conclusion": "failure", "run_id": 9, "log": "first\nsecond\n"},
			map[string]any{"name": "ticks", "conclusion": "failure", "log": strings.Repeat(string(rune(96)), 3) + "\nraw\n"}},
	}
	got, err := Format(value, "markdown", "en")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"## Communication Style\n- **comments**: clear\n- **machine_outputs**: valid", "## Member Capabilities\n### Rules\nkeep context",
		"## Failed job logs", "### test (failure)", strings.Repeat(string(rune(96)), 3) + "text\nfirst\nsecond\n",
		strings.Repeat(string(rune(96)), 4) + "text\n" + strings.Repeat(string(rune(96)), 3) + "\nraw\n",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in %s", want, got)
		}
	}
	json, err := Format(map[string]any{"body": "日本語\n"}, "json", "en")
	if err != nil || json != "{\"body\":\"日本語\\n\"}" {
		t.Fatalf("%q %v", json, err)
	}
}
