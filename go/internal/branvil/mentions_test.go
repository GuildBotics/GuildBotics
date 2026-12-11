package branvil_test

import (
	"bytes"
	"reflect"
	"slices"
	"strings"
	"testing"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
)

// mentionOne is the API path of the world's first ticket, and mentionQuery
// the workspace tickets that mention the caller.
func mentionOne(w *branviltest.World) string { return w.RepoPath() + "/tickets/1" }

const mentionQuery = "/workspaces/" + branviltest.WS + "/tickets?mentions=me"

func TestMentionsUseAsciiBoundariesExistingMembersAndOccurrenceOrder(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	w.Member(w.Owner, "build.bot", "agent")
	w.Member(w.Owner, "agent_x", "agent")
	w.Ticket("Mention grammar")
	one := mentionOne(w)
	for _, c := range []struct {
		body string
		want []any
	}{
		{"@ROWAN, @MIRA @rowan @missing @build.bot. @agent_x!", []any{"rowan", "mira", "build.bot", "agent_x"}},
		{"x@mira _@mira .@mira @@mira -@mira", []any{}},
		{"@mirax @mira-bot @mira_bot @mira.bot @mira.-bot", []any{}},
		{"日本語@MIRA。 (@rowan)\n@build.bot", []any{"mira", "rowan", "build.bot"}},
		{"@mira. @rowan.. @agent_x._suffix", []any{"mira", "rowan"}},
		{"@build.bot-extra @build.bot.more @build.bot_ @BUILD.BOT.", []any{"build.bot"}},
		{"mira@example.com https://example.test/@rowan", []any{"rowan"}},
	} {
		updated := w.Want(200, "PATCH", one, w.Mira, map[string]any{"body": c.body})
		if got := updated.At("ticket", "mentions").V; !reflect.DeepEqual(got, c.want) {
			t.Errorf("body %q: %v", c.body, got)
		}
		comment := w.Want(201, "POST", one+"/comments", w.Rowan, map[string]any{"body": c.body})
		if got := comment.At("mentions").V; !reflect.DeepEqual(got, c.want) {
			t.Errorf("comment %q: %v", c.body, got)
		}
	}
	// The title is not a source of mentions.
	w.Patch(one, w.Mira, map[string]any{"body": "none", "title": "@mira"})
	if got := w.OK(one, w.Mira).At("mentions").V; !reflect.DeepEqual(got, []any{}) {
		t.Errorf("the title mentions: %v", got)
	}
}

func TestQueryDeduplicatesPagesAndTracksEachSourceIndependently(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	one := mentionOne(w)
	tickets := w.RepoPath() + "/tickets"
	w.Ticket("Unassigned in new")
	w.Patch(one, w.Mira, map[string]any{"body": "@mira"})
	var comments []branviltest.J
	for range 3 {
		comments = append(comments, w.Want(201, "POST", one+"/comments", w.Rowan, map[string]any{"body": "@MIRA @rowan"}))
	}
	two := w.Ticket("Comment only")
	w.Post(tickets+"/2/comments", w.Rowan, map[string]any{"body": "@mira"})
	three := w.Ticket("Closed mention")
	w.Patch(tickets+"/3", w.Owner, map[string]any{"body": "@mira", "state": "closed"})
	four := w.Ticket("No mention")

	// Multiple repositories in the requested workspace, and another workspace.
	w.Want(201, "POST", "/workspaces", w.Owner, map[string]any{"name": "elsewhere"})
	for _, repo := range []string{"acme/other", "elsewhere/demo"} {
		w.Want(201, "POST", "/repos", w.Owner, map[string]any{"path": repo})
		w.Want(201, "POST", "/repos/"+branviltest.Encode(repo)+"/tickets", w.Mira, map[string]any{"title": repo, "body": "@mira"})
	}
	// A PR comment mentioning a member never makes its linked ticket a match.
	w.PushChange("mention-test", "f.txt", "change\n")
	p := w.OpenPull("mention-test", []any{
		map[string]any{"url": two.S("url"), "closes": false},
		map[string]any{"url": four.S("url"), "closes": false},
	})
	pc := w.Want(201, "POST", w.RepoPath()+"/pulls/"+p.At("number").String()+"/comments", w.Rowan, map[string]any{"body": "@mira"})
	if got := pc.At("mentions").V; !reflect.DeepEqual(got, []any{"mira"}) {
		t.Errorf("the pull request comment's mentions: %v", got)
	}

	cursor := ""
	var urls []string
	for {
		page := w.OK(mentionQuery+"&limit=1"+cursor, w.Mira)
		items := page.Items("items")
		if len(items) != 1 {
			t.Fatalf("page: %v", page)
		}
		urls = append(urls, items[0].S("url"))
		next := page.S("next_cursor")
		if next == "" {
			break
		}
		if status, _ := w.Get(mentionQuery+"&state=all&cursor="+next, w.Mira); status != 400 {
			t.Errorf("a cursor of another query: %d", status)
		}
		if status, _ := w.Get(mentionQuery+"&cursor="+next, w.Rowan); status != 400 {
			t.Errorf("a cursor of another member: %d", status)
		}
		cursor = "&cursor=" + next
	}
	if len(urls) != 3 {
		t.Errorf("urls: %v", urls)
	}
	slices.Sort(urls)
	if len(slices.Compact(slices.Clone(urls))) != 3 {
		t.Errorf("repeated urls: %v", urls)
	}
	for _, url := range urls {
		if !strings.Contains(url, "/acme/") || url == three.S("url") || url == four.S("url") {
			t.Errorf("listed %s", url)
		}
	}
	all := w.OK(mentionQuery+"&state=all&comments=none", w.Mira)
	if len(all.Items("items")) != 4 {
		t.Errorf("all: %v", all)
	}
	for _, item := range all.Items("items") {
		if !reflect.DeepEqual(item.At("comments").V, []any{}) {
			t.Errorf("comments=none: %v", item)
		}
	}
	if closed := w.OK(mentionQuery+"&state=closed", w.Mira); closed.S("items", 0, "url") != three.S("url") {
		t.Errorf("closed: %v", closed)
	}
	var card branviltest.J
	for _, item := range w.OK(mentionQuery, w.Mira).Items("items") {
		if item.S("url") == two.S("url") {
			card = item
		}
	}
	if !reflect.DeepEqual(card.At("comments", 0, "mentions").V, []any{"mira"}) || card.S("pull_requests", 0, "url") != p.S("url") {
		t.Errorf("the commented ticket: %v", card)
	}
	for _, suffix := range []string{"?mentions=rowan", "", "?mentions=me&state=bad", "?mentions=me&comments=bad"} {
		if status, _ := w.Get("/workspaces/"+branviltest.WS+"/tickets"+suffix, w.Mira); status != 400 {
			t.Errorf("%q: %d", suffix, status)
		}
	}
	if status, _ := w.Get("/workspaces/missing/tickets?mentions=me", w.Mira); status != 404 {
		t.Errorf("a missing workspace: %d", status)
	}
	runner := w.Member(w.Owner, "mention-runner", "runner")
	if status, _ := w.Get(mentionQuery, runner); status != 403 {
		t.Errorf("a runner: %d", status)
	}
	if status, _ := w.Get(mentionQuery, "invalid"); status != 401 {
		t.Errorf("an invalid token: %d", status)
	}

	// Remove the body's mention, then edit and delete comments one at a time.
	w.Patch(one, w.Mira, map[string]any{"body": "removed"})
	for i, c := range comments {
		path := one + "/comments/" + c.S("id")
		if i == 0 {
			edited := w.Want(200, "PATCH", path, w.Rowan, map[string]any{"body": "@rowan only"})
			if !reflect.DeepEqual(edited.At("mentions").V, []any{"rowan"}) {
				t.Errorf("edited: %v", edited)
			}
		} else {
			w.Want(204, "DELETE", path, w.Rowan, nil)
		}
		listed := false
		for _, item := range w.OK(mentionQuery, w.Mira).Items("items") {
			listed = listed || (item.S("key") == "1" && item.S("repository") == branviltest.Repo)
		}
		if listed != (i < 2) {
			t.Errorf("after comment %d the ticket is listed: %v", i, listed)
		}
	}
	w.Stop()
	var out bytes.Buffer
	if err := branvil.Check(w.Data, &out); err != nil {
		t.Errorf("check: %v\n%s", err, out.String())
	}
}
