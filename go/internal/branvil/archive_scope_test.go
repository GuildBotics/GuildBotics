package branvil_test

import (
	"bytes"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"go.etcd.io/bbolt"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
)

// archiveRoute is a change route under a repository and what an archived
// repository answers to it: refused with `409 repo_archived` when refused
// (sent with body, none when nil), otherwise not a change of the
// repository.
type archiveRoute struct {
	method, path string
	refused      bool
	body         any
}

// archiveClassification is every non-GET route under a repository that the
// service declares, classified. A new route fails
// TestEveryChangeRouteOfAnArchivedRepositoryIsRefusedAndWritesNothing until
// it is added here.
func archiveClassification(head string) []archiveRoute {
	reaction := map[string]any{"target_id": "x", "reaction": "ack"}
	return []archiveRoute{
		{"PATCH", "/repos/{repo}", true, map[string]any{"revision": 3, "labels": []any{}}},
		{"POST", "/repos/{repo}/releases", true, map[string]any{"sha": head}},
		{"POST", "/repos/{repo}/markdown", false, nil}, // renders text, stores nothing
		{"PATCH", "/repos/{repo}/pulls/{number}", true, map[string]any{"title": "t"}},
		{"POST", "/repos/{repo}/pulls/{number}/comments", true, map[string]any{"body": "b"}},
		{"POST", "/repos/{repo}/pulls/{number}/reviews", true, map[string]any{"verdict": "approve", "commit": head}},
		{"POST", "/repos/{repo}/pulls/{number}/threads/{id}/replies", true, map[string]any{"body": "b"}},
		{"PUT", "/repos/{repo}/pulls/{number}/threads/{id}/resolved", true, map[string]any{"resolved": true}},
		{"POST", "/repos/{repo}/pulls/{number}/reactions", true, reaction},
		{"DELETE", "/repos/{repo}/pulls/{number}/reactions", true, reaction},
		{"PUT", "/repos/{repo}/pulls/{number}/reviewers/{name}", true, nil},
		{"DELETE", "/repos/{repo}/pulls/{number}/reviewers/{name}", true, nil},
		{"POST", "/repos/{repo}/pulls/{number}/merge", true, map[string]any{"expected_head": head, "expected_base": head}},
		{"POST", "/repos/{repo}/pulls/{number}/publish", true, map[string]any{"expected_head": head, "expected_base": head}},
		{"PUT", "/repos/{repo}/upstream", true, upstreamSetting()},
		{"DELETE", "/repos/{repo}/upstream", true, nil},
		{"POST", "/repos/{repo}/upstream/refresh", true, nil},
		{"POST", "/repos/{repo}/pulls/{number}/close", true, nil},
		{"POST", "/repos/{repo}/pulls/{number}/reopen", true, nil},
		{"POST", "/repos/{repo}/tickets", true, map[string]any{"title": "t", "body": "b"}},
		{"PATCH", "/repos/{repo}/tickets/{number}", true, map[string]any{"title": "t"}},
		{"DELETE", "/repos/{repo}/tickets/{number}", true, nil},
		{"POST", "/repos/{repo}/attachments", true, map[string]any{}},
		{"POST", "/repos/{repo}/tickets/{number}/comments", true, map[string]any{"body": "b"}},
		{"PATCH", "/repos/{repo}/tickets/{number}/comments/{id}", true, map[string]any{"body": "b"}},
		{"DELETE", "/repos/{repo}/tickets/{number}/comments/{id}", true, nil},
		{"POST", "/repos/{repo}/tickets/{number}/reactions", true, reaction},
		{"DELETE", "/repos/{repo}/tickets/{number}/reactions", true, reaction},
		{"PUT", "/repos/{repo}/tickets/{number}/assignee", true, map[string]any{"name": "rowan"}},
		{"DELETE", "/repos/{repo}/tickets/{number}/assignee", true, nil},
		{"PUT", "/repos/{repo}/tickets/{number}/board", true, map[string]any{"lane": "ready"}},
		{"PUT", "/repos/{repo}/tickets/{number}/repository", true, map[string]any{"repository": archiveOther}},
		{"POST", "/repos/{repo}/jobs/{id}/retry", true, map[string]any{}},
		{"POST", "/repos/{repo}/jobs/{id}/cancel", false, nil}, // stops CI work, starts none
	}
}

// archiveMemberOnly are the members' changes that only the test server
// routes.
func archiveMemberOnly(head string) []archiveRoute {
	return []archiveRoute{
		{"POST", "/repos/{repo}/pulls", true, map[string]any{"head": "topic", "title": "t"}},
		{"POST", "/repos/{repo}/pulls/{number}/inline-comments", true,
			map[string]any{"body": "b", "commit": head, "path": "a.txt", "line": 1, "side": "RIGHT"}},
		{"POST", "/repos/{repo}/pulls/{number}/checks/yield", false, nil}, // gives up CI work, starts none
	}
}

// archiveTables are every table of the database of a stopped server, by
// name, with its keys and values.
func archiveTables(t *testing.T, data string) map[string][][2]string {
	t.Helper()
	db, err := bbolt.Open(branvil.Layout(data).DB(), 0o600, &bbolt.Options{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	out := map[string][][2]string{}
	if err := db.View(func(tx *bbolt.Tx) error {
		return tx.ForEach(func(name []byte, b *bbolt.Bucket) error {
			rows := [][2]string{}
			err := b.ForEach(func(k, v []byte) error {
				rows = append(rows, [2]string{string(k), string(v)})
				return nil
			})
			out[string(name)] = rows
			return err
		})
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestEveryChangeRouteOfAnArchivedRepositoryIsRefusedAndWritesNothing(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	w.Want(201, "POST", "/repos", w.Owner, map[string]any{"path": archiveOther, "default_branch": "main"})
	number := w.Ticket("Kept").S("key")
	commentID := w.Want(201, "POST", w.RepoPath()+"/tickets/"+number+"/comments", w.Mira,
		map[string]any{"body": "c"}).S("id")
	// CI work, so that its retry is refused for the archiving alone.
	w.PushChange("topic", ".guildbotics-ci.toml", branviltest.Pipeline("test"))
	head := w.PushChange("topic", "a.txt", "a\n")
	pullNumber := w.OpenPull("topic", []any{}).At("number").String()
	archiveSet(w, branviltest.Repo, true)
	attempt := w.Want(200, "GET", w.RepoPath()+"/pulls/"+pullNumber+"/checks", w.Owner, nil).S("checks", 0, "attempt_id")
	if attempt == "" {
		t.Fatal("no CI attempt to retry")
	}

	// The routes, as the server declares them, are exactly those classified.
	table := archiveClassification(head)
	var declared, classified []string
	for _, r := range w.Service.RouteInventory() {
		if r.Method != "GET" && strings.HasPrefix(r.Path, branvil.APIPrefix+"/repos/{repo}") {
			declared = append(declared, r.Method+" "+strings.TrimPrefix(r.Path, branvil.APIPrefix))
		}
	}
	for _, r := range table {
		classified = append(classified, r.method+" "+r.path)
	}
	slices.Sort(declared)
	slices.Sort(classified)
	if !slices.Equal(declared, classified) {
		t.Fatalf("declared %v,\nclassified %v", declared, classified)
	}

	// The database as it is with the service stopped, once a start has
	// written what a start writes.
	w.Restart()
	push := w.FixtureToken("mira", "push")
	w.Stop()
	before := archiveTables(t, w.Data)
	w.Restart()
	for _, r := range append(table, archiveMemberOnly(head)...) {
		if !r.refused {
			continue
		}
		n := number
		if strings.Contains(r.path, "/pulls/") {
			n = pullNumber
		}
		id := attempt
		if strings.Contains(r.path, "/comments/") {
			id = commentID
		}
		url := strings.NewReplacer("{repo}", branviltest.Encode(branviltest.Repo), "{number}", n,
			"{id}", id, "{name}", "rowan").Replace(r.path)
		var status int
		var v any
		if strings.HasSuffix(r.path, "/attachments") {
			// An image, so that only the archiving refuses it.
			req, err := http.NewRequest("POST", w.URL+branvil.APIPrefix+url, bytes.NewReader(archivePNG))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+w.Owner)
			status, v = w.Do(req)
		} else {
			status, v = w.Call(r.method, url, w.Owner, r.body)
		}
		what := r.method + " " + r.path
		branviltest.WantError(t, status, v, 409, "repo_archived", what)
		if msg := (branviltest.J{V: v}).S("error", "message"); !strings.Contains(msg, branviltest.Repo) {
			t.Errorf("%s: %v", what, v)
		}
	}
	w.Git("commit", "--allow-empty", "-qm", "late")
	remote := w.URL + "/git/" + branviltest.Repo + ".git"
	out, err := branviltest.GitHTTP(t, w.Work, "mira", push, "push", remote, "HEAD:refs/heads/late")
	if err == nil || !strings.Contains(out, "Repository "+branviltest.Repo+" is archived") {
		t.Errorf("push to an archived repository: %v %s", err, out)
	}
	w.Want(http.StatusNotFound, "GET", w.RepoPath()+"/branches/late", w.Mira, nil)
	w.Stop()
	after := archiveTables(t, w.Data)
	// Only the tokens' last use is recorded.
	var changed []string
	for name, rows := range before {
		if name != "tokens" && !reflect.DeepEqual(after[name], rows) {
			changed = append(changed, name)
		}
	}
	slices.Sort(changed)
	if len(changed) != 0 {
		t.Errorf("changed tables: %v", changed)
	}
	if len(after) != len(before) {
		t.Errorf("%d tables after, %d before", len(after), len(before))
	}
}
