package api

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"testing"
	"time"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
)

func TestTimelineReadsCIOnlyForStartedTickets(t *testing.T) {
	world := branviltest.NewWorld(t, nil)
	runner := branviltest.NewRunner(world, "runner1")
	var first, merged branviltest.J
	for i, lane := range []string{"in_progress", "ready", "ready"} {
		branch := fmt.Sprintf("ticket/%d", i+1)
		world.Git("checkout", "-q", "main")
		ticket := world.Want(201, "POST", world.RepoPath()+"/tickets", world.Owner, map[string]any{
			"title": branch, "lane": lane,
		})
		head := world.PushChange(branch, ".guildbotics-ci.toml", branviltest.Pipeline("test")+"\n# "+branch+"\n")
		pull := world.OpenPull(branch, []map[string]any{{"url": ticket.S("url")}})
		job := runner.ClaimHead(head)
		if status, summary := runner.Finish(job, "success"); status != http.StatusOK {
			t.Fatalf("%d %v", status, summary)
		}
		switch i {
		case 0:
			first = pull
		case 2:
			merged = pull
		}
	}
	world.Want(http.StatusOK, "POST", world.PullPath(3)+"/merge", world.Owner,
		map[string]any{"expected_head": merged.S("head_sha"), "expected_base": merged.S("base_sha")})
	host, err := world.Service.App.Timeline()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	tl := timeline{host: host, now: now, activityWindow: activityWindow{start: now.Add(-time.Hour), end: now.Add(time.Hour)},
		attempts: map[string][]branvil.AttemptSummary{}, pulls: map[timelineItem]*branvil.PullView{}}
	closed, err := host.Closed("acme", tl.start.Format(time.RFC3339Nano), nil)
	if err != nil {
		t.Fatal(err)
	}
	items, err := tl.ciTickets(t.Context(), "acme", closed)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].key != "1" ||
		!slices.Equal(slices.Collect(maps.Keys(tl.attempts)), []string{first.S("url")}) || len(tl.pulls) != 1 {
		t.Fatalf("tickets %v, read attempts from %v and pulls %v", items, slices.Collect(maps.Keys(tl.attempts)), slices.Collect(maps.Keys(tl.pulls)))
	}
}
