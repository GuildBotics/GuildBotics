package branvil

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
)

const referenceBase = "http://127.0.0.1:7878"

func referenceNames(markdown string) []string {
	names := []string{}
	for _, f := range referencesIn(markdown, referenceBase) {
		names = append(names, markdown[f.start:f.end])
	}
	return names
}

func TestSharedDisplayAndPublishingExamples(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../../crates/branvil/tests/fixtures/markdown-references.json")
	if err != nil {
		t.Fatal(err)
	}
	var examples struct {
		Cases []struct {
			Name   string   `json:"name"`
			Source string   `json:"source"`
			Found  []string `json:"found"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &examples); err != nil {
		t.Fatal(err)
	}
	for _, c := range examples.Cases {
		if got := referenceNames(c.Source); !slices.Equal(got, c.Found) {
			t.Errorf("%s: got %q, want %q", c.Name, got, c.Found)
		}
	}
}

func TestReferencesAreFoundInProseOnly(t *testing.T) {
	t.Parallel()
	md := "Fixes #2 and acme/other#4, see !3.\n\n" +
		"`#5` stays, [#6](http://x) stays, <b>#7</b> stays.\n\n" +
		"```\n#8 in a block\n```\n\n    #9 indented\n\n" +
		"- item #10\n> quoted #11\n\n# Heading #12\n"
	want := []string{"#2", "acme/other#4", "!3", "#10", "#11", "#12"}
	if got := referenceNames(md); !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestOnlyWholeReferencesCount(t *testing.T) {
	t.Parallel()
	for md, want := range map[string][]string{
		"a#2 #0 #2a abc!1 x_#3 issue#4 GH-5 v1.0#6": {},
		"(#2) [x] #3, #4.":                          {"#2", "#3", "#4"},
	} {
		if got := referenceNames(md); !slices.Equal(got, want) {
			t.Errorf("%q: got %q, want %q", md, got, want)
		}
	}
}

func TestBranvilUrlsAreReferences(t *testing.T) {
	t.Parallel()
	md := "See http://127.0.0.1:7878/workspaces/acme/repos/demo/tickets/3 and " +
		"http://127.0.0.1:7878/workspaces/acme/repos/demo/pulls/4, not " +
		"http://127.0.0.1:7878/workspaces/acme/repos/demo/jobs/5 or https://github.com/a/b/issues/6."
	found := referencesIn(md, referenceBase)
	if len(found) != 2 {
		t.Fatalf("got %d references, want 2", len(found))
	}
	if want := (reference{refTicket, "acme/demo", 3, true}); found[0].ref != want {
		t.Errorf("got %+v, want %+v", found[0].ref, want)
	}
	if found[1].ref.kind != refPull {
		t.Errorf("got kind %v, want pull", found[1].ref.kind)
	}
}

func TestRewritingReplacesWhatIsAnsweredAndKeepsTheRest(t *testing.T) {
	t.Parallel()
	out := rewriteReferences("Fixes #2 and #3 (`#2`).", referenceBase, func(r reference) (string, bool) {
		return "#7", r.number == 2
	})
	if want := "Fixes #7 and #3 (`#2`)."; out != want {
		t.Errorf("got %q, want %q", out, want)
	}
}
