package branvil_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
)

func shownNotices(w *branviltest.World, workspace string) []branviltest.J {
	w.T.Helper()
	return w.OK("/workspaces/"+workspace+"/notices", w.Owner).Items("items")
}

// sameNotice is the notice of the screen whose headline, link and rest are
// the message the webhook received, which the screen shows once, of the kind.
func sameNotice(t *testing.T, w *branviltest.World, kind, text string) branviltest.J {
	t.Helper()
	shown := slices.DeleteFunc(shownNotices(w, "acme"), func(n branviltest.J) bool {
		parts := slices.DeleteFunc([]string{n.S("title"), n.S("url"), n.S("body")}, func(s string) bool { return s == "" })
		return strings.Join(parts, "\n") != text
	})
	if len(shown) != 1 {
		t.Fatalf("the screen shows %d notices of:\n%s", len(shown), text)
	}
	if title := shown[0].S("title"); title == "" || strings.Contains(title, "\n") || strings.Contains(title, "://") {
		t.Errorf("headline %q", title)
	}
	if got := shown[0].S("kind"); got != kind {
		t.Errorf("kind %q, want %q", got, kind)
	}
	return shown[0]
}

func TestTheOwnerSeesTheNoticesOfAWorkspaceAndTheHub(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	w.Want(201, "POST", "/workspaces", w.Owner, map[string]any{"name": "elsewhere"})
	events := w.Events(w.Owner)
	notify := func(n branvil.OwnerNotice) {
		t.Helper()
		if err := w.Service.Notify(t.Context(), n); err != nil {
			t.Fatal(err)
		}
	}
	// Without a webhook a notice is delivered by being kept, and not sent later.
	notify(branvil.OwnerNotice{Key: "first", Workspace: "acme", Title: "First", URL: w.URL + "/workspaces/acme/tickets", Body: "More\nof it"})
	notify(branvil.OwnerNotice{Workspace: "elsewhere", Title: "Other"})
	notify(branvil.OwnerNotice{Title: "Hub"})
	events.Expect(map[string]any{"kind": "notice", "path": "acme"}, map[string]any{"kind": "notice", "path": ""})

	titles := func(workspace string) []string {
		t.Helper()
		var out []string
		for _, n := range shownNotices(w, workspace) {
			out = append(out, n.S("title"))
		}
		return out
	}
	if got := titles("acme"); !slices.Equal(got, []string{"Hub", "First"}) {
		t.Errorf("acme shows %q", got)
	}
	if got := titles("elsewhere"); !slices.Equal(got, []string{"Hub", "Other"}) {
		t.Errorf("elsewhere shows %q", got)
	}
	page := w.OK("/workspaces/acme/notices?limit=1", w.Owner)
	rest := w.OK("/workspaces/acme/notices?limit=1&cursor="+branviltest.Encode(page.S("next_cursor")), w.Owner).Items("items")
	if hub := page.Items("items"); len(hub) != 1 || !hub[0].B("hub") || len(rest) != 1 || rest[0].B("hub") ||
		rest[0].S("url") != w.URL+"/workspaces/acme/tickets" || rest[0].S("body") != "More\nof it" {
		t.Errorf("pages: %v, %v", page, rest)
	}

	unseen := func(workspace string, want float64) {
		t.Helper()
		if got := w.OK("/workspaces/"+workspace+"/notices/unseen", w.Owner); got.N("count") != want {
			t.Errorf("%s has %v, want %v unseen", workspace, got, want)
		}
	}
	unseen("acme", 2)
	unseen("elsewhere", 2)
	seen := map[string]any{"through": page.Items("items")[0].N("id")}
	w.Want(403, "GET", "/workspaces/acme/notices", w.Mira, nil)
	w.Want(403, "GET", "/workspaces/acme/notices/unseen", w.Mira, nil)
	w.Want(403, "PUT", "/workspaces/acme/notices/seen", w.Mira, seen)
	w.Want(403, "POST", "/admin/notices", w.Mira, map[string]any{"key": "k", "title": "Forged", "body": "", "sent": true})
	w.Want(404, "PUT", "/workspaces/acme/notices/seen", w.Owner, map[string]any{"through": 99})
	unseen("acme", 2)
	// What the Hub says is seen in every workspace, the rest in its own.
	w.Want(204, "PUT", "/workspaces/acme/notices/seen", w.Owner, seen)
	events.Expect(map[string]any{"kind": "notice", "path": "", "actor": "owner"})
	unseen("acme", 0)
	unseen("elsewhere", 1)
	// A list read earlier does not take back what was seen since.
	w.Want(204, "PUT", "/workspaces/acme/notices/seen", w.Owner, map[string]any{"through": 1})
	unseen("acme", 0)

	later := ownerNotices(t, w)
	notify(branvil.OwnerNotice{Key: "again", Workspace: "acme", Title: "Second"})
	if got := <-later; got != "Second" {
		t.Errorf("a webhook set later received %q", got)
	}
	unseen("acme", 1)
	w.Stop()
	if len(later) != 0 {
		t.Errorf("a webhook set later received %q", <-later)
	}
}

// The processes that maintain the Hub hand it their notices, which it sends
// unless they reached the webhook while it was stopped.
func TestTheHubKeepsTheNoticesOfItsMaintenanceOnce(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	var calls, status atomic.Int32
	status.Store(500)
	hook := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		out.WriteHeader(int(status.Load()))
	}))
	defer hook.Close()
	setGitHubWebhook(w, hook)
	request := func(key string, sent bool) error {
		return branvil.RequestNotice(t.Context(), w.URL, w.Owner, key, "Updates stopped\nDisk is full.", sent)
	}
	if err := request("stopped", false); err == nil || !strings.Contains(err.Error(), "500") {
		t.Errorf("refused delivery: %v", err)
	}
	if err := request("refused, then sent while down", false); err == nil {
		t.Error("a refused delivery succeeded")
	}
	status.Store(200)
	// A notice the webhook has is not sent again, however it got there.
	for _, key := range []string{"stopped", "refused, then sent while down", "while down"} {
		for _, sent := range []bool{key != "stopped", false} {
			if err := request(key, sent); err != nil {
				t.Error(err)
			}
		}
	}
	if got := shownNotices(w, "acme"); calls.Load() != 3 || len(got) != 3 || !got[0].B("hub") || got[0].S("kind") != "hub_update" ||
		got[0].S("title") != "Updates stopped" || got[0].S("body") != "Disk is full." {
		t.Errorf("%d sent, shown %v", calls.Load(), got)
	}
}

// A caller that went away asks again while the webhook has yet to answer: the
// Hub sends the notice again only if the webhook refuses it.
func TestTheHubDecidesOnARepeatedNoticeOnceTheWebhookAnswered(t *testing.T) {
	t.Parallel()
	for _, status := range []int{200, 500} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			w := branviltest.NewWorld(t, nil)
			arrived, answer := make(chan struct{}, 2), make(chan int, 2)
			hook := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, _ *http.Request) {
				arrived <- struct{}{}
				if status, open := <-answer; open {
					out.WriteHeader(status)
				}
			}))
			defer hook.Close()
			defer close(answer)
			setGitHubWebhook(w, hook)
			request := func(ctx context.Context) <-chan error {
				done := make(chan error, 1)
				go func() {
					done <- branvil.RequestNotice(ctx, w.URL, w.Owner, "stopped", "Updates stopped", false)
				}()
				return done
			}
			ctx, leave := context.WithCancel(t.Context())
			first := request(ctx)
			<-arrived
			leave()
			if err := <-first; err == nil {
				t.Fatal("the caller did not go away")
			}
			second := request(t.Context())
			select {
			case <-arrived:
				t.Fatal("sent again before the webhook answered")
			case <-time.After(200 * time.Millisecond):
			}
			answer <- status
			answer <- 200
			if err := <-second; err != nil {
				t.Fatal(err)
			}
			if again := len(arrived) == 1; again != (status != 200) {
				t.Errorf("sent again: %v", again)
			}
			if got := shownNotices(w, "acme"); len(got) != 1 {
				t.Errorf("shown %v", got)
			}
		})
	}
}
