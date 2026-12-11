package branvil_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/branvil/store"
)

func TestResolvedMarkdownMatchesTheSharedGuiExamplesAndTracksState(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../../crates/branvil/tests/fixtures/markdown-references.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		BaseURL string `json:"base_url"`
		Targets []struct {
			Title string `json:"title"`
		} `json:"targets"`
		Cases []struct {
			Name, Source, Markdown string
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	w := branviltest.NewWorld(t, nil)
	targets := fixture.Targets
	w.Ticket(targets[0].Title)
	w.Ticket(targets[1].Title)
	w.Want(200, "PATCH", w.RepoPath()+"/tickets/2", w.Owner, map[string]any{"state": "closed", "state_reason": "completed"})
	for n := 1; n <= 3; n++ {
		branch := fmt.Sprintf("reference-%d", n)
		w.PushChange(branch, fmt.Sprintf("%d.txt", n), "change\n")
		w.OpenPull(branch, []any{})
		path := fmt.Sprintf("%s/pulls/%d", w.RepoPath(), n)
		w.Want(200, "PATCH", path, w.Mira, map[string]any{"title": targets[n+1].Title})
		if n <= 2 {
			w.Want(200, "POST", path+"/close", w.Owner, map[string]any{})
		}
	}
	w.Want(200, "POST", w.RepoPath()+"/pulls/1/reopen", w.Owner, map[string]any{})
	const other = "acme/other"
	otherPath := "/repos/" + branviltest.Encode(other)
	w.Want(201, "POST", "/repos", w.Owner, map[string]any{"path": other, "default_branch": "main"})
	otherBare := branvil.Layout(w.Data).RepoDir(other)
	w.Git("push", "-q", otherBare, "main:refs/heads/main")
	w.PushChange("other-change", "other.txt", "other\n")
	w.Git("push", "-q", otherBare, "HEAD:refs/heads/other-change")
	w.Want(201, "POST", otherPath+"/tickets", w.Mira, map[string]any{"title": targets[5].Title})
	w.Want(201, "POST", otherPath+"/pulls", w.Mira, map[string]any{"head": "other-change", "title": targets[6].Title})
	// Merging is #634's: the third pull request is merged in its record, as
	// a merge leaves it.
	w.Stop()
	db := branvil.Layout(w.Data).DB()
	branviltest.EditRecords(t, db, store.Pulls, func(p map[string]any) {
		if p["title"] == targets[4].Title {
			p["state"], p["merged"] = "closed", true
			p["closed_at"], p["merged_at"], p["merge_sha"] = p["updated_at"], p["updated_at"], p["head_sha"]
		}
	})
	if err := branvil.Reindex(w.Data, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	w.Restart()

	endpoint := w.RepoPath() + "/markdown"
	for _, c := range fixture.Cases {
		source := strings.ReplaceAll(c.Source, fixture.BaseURL, w.URL)
		expected := strings.ReplaceAll(strings.ReplaceAll(c.Markdown, fixture.BaseURL, w.URL),
			"&#104;"+fixture.BaseURL[1:], "&#104;"+w.URL[1:])
		got := w.Want(200, "POST", endpoint, w.Mira, map[string]any{"source": source})
		if !reflect.DeepEqual(got.V, map[string]any{"markdown": expected}) {
			t.Errorf("%s:\n got %v\nwant %s", c.Name, got.S("markdown"), expected)
		}
	}
	// No cached status: closing a cross-repository target changes the next
	// answer.
	w.Want(200, "PATCH", otherPath+"/tickets/1", w.Owner, map[string]any{"state": "closed", "state_reason": "not_planned"})
	if got := w.Want(200, "POST", endpoint, w.Mira, map[string]any{"source": "acme/other#1"}); !strings.Contains(got.S("markdown"), `data-branvil-state="closed"`) {
		t.Errorf("a closed target: %v", got)
	}
	// Input and visibility obey the same boundary as ticket and PR reads.
	runner := w.Member(w.Owner, "reference-runner", "runner")
	for _, c := range []struct {
		path, token string
		body        map[string]any
		status      int
	}{
		{endpoint, "invalid", map[string]any{"source": "#1"}, 401},
		{endpoint, runner, map[string]any{"source": "#1"}, 403},
		{"/repos/missing%2Frepo/markdown", w.Mira, map[string]any{"source": "#1"}, 404},
		{endpoint, w.Mira, map[string]any{"source": "", "unknown": true}, 400},
		{endpoint, w.Mira, map[string]any{"source": strings.Repeat("x", 256<<10+1)}, 413},
	} {
		if status, v := w.Post(c.path, c.token, c.body); status != c.status {
			t.Errorf("%s as %.8s: %d %v, not %d", c.path, c.token, status, v, c.status)
		}
	}
	if got := w.Want(200, "POST", endpoint, w.Owner, map[string]any{"source": ""}); !reflect.DeepEqual(got.V, map[string]any{"markdown": ""}) {
		t.Errorf("empty source: %v", got)
	}
}
