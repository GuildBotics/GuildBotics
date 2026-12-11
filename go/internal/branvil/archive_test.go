package branvil_test

import (
	"bytes"
	"net/http"
	"testing"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
)

const archiveOther = "acme/other"

// archivePNG is enough of a PNG for the upload to take it as one.
var archivePNG = []byte("\x89PNG\r\n\x1a\nimage")

// archiveSet archives or unarchives repo as the owner.
func archiveSet(w *branviltest.World, repo string, archived bool) {
	w.T.Helper()
	path := "/repos/" + branviltest.Encode(repo)
	revision := w.OK(path, w.Owner).N("revision")
	v := w.Want(200, "PATCH", path, w.Owner, map[string]any{"revision": revision, "archived": archived})
	if v.B("archived") != archived {
		w.T.Errorf("archived: %v", v)
	}
}

func TestAnArchivedRepositoryStillReadsAndUnarchivingRestoresChanges(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	w.Want(201, "POST", "/repos", w.Owner, map[string]any{"path": archiveOther, "default_branch": "main"})
	// An image uploaded to the repository, and its ticket moved out of it.
	req, err := http.NewRequest("POST", w.URL+branvil.APIPrefix+w.RepoPath()+"/attachments?name=shot.png", bytes.NewReader(archivePNG))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+w.Mira)
	status, image := w.Do(req)
	if status != 201 {
		t.Fatalf("upload: %d %v", status, image)
	}
	imageURL := branviltest.J{V: image}.S("url")
	moved := w.Want(201, "POST", w.RepoPath()+"/tickets", w.Mira, map[string]any{"title": "Moved", "body": "![shot](" + imageURL + ")"})
	oldKey := moved.S("key")
	newURL := w.Want(200, "PUT", w.RepoPath()+"/tickets/"+oldKey+"/repository", w.Mira,
		map[string]any{"repository": archiveOther}).S("ticket", "url")
	kept := w.Want(201, "POST", w.RepoPath()+"/tickets", w.Mira, map[string]any{"title": "Kept", "body": "b", "lane": "ready"})
	keptPath := w.RepoPath() + "/tickets/" + kept.S("key")
	active := w.Want(201, "POST", "/repos/"+branviltest.Encode(archiveOther)+"/tickets", w.Mira, map[string]any{"title": "Active", "body": "b"})
	archiveSet(w, branviltest.Repo, true)

	// Reads: the repository, its ticket, the moved ticket by its old
	// address, and the image the moved ticket shows.
	if !w.OK(w.RepoPath(), w.Rowan).B("archived") {
		t.Error("the repository is not archived")
	}
	if got := w.OK(keptPath, w.Rowan).S("title"); got != "Kept" {
		t.Errorf("kept: %q", got)
	}
	if got := w.OK(w.RepoPath()+"/tickets/"+oldKey, w.Rowan).S("url"); got != newURL {
		t.Errorf("the moved ticket's url %q, not %q", got, newURL)
	}
	req, err = http.NewRequest("GET", w.URL+imageURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+w.Rowan)
	if status, _ := w.Do(req); status != 200 {
		t.Errorf("the image: %d", status)
	}
	// The moved ticket changes in the repository it is in now, by its old
	// address too.
	w.Want(201, "POST", w.RepoPath()+"/tickets/"+oldKey+"/comments", w.Mira, map[string]any{"body": "still active"})
	// No ticket moves into it.
	status, v := w.Put("/repos/"+branviltest.Encode(archiveOther)+"/tickets/"+active.S("key")+"/repository", w.Mira,
		map[string]any{"repository": branviltest.Repo})
	branviltest.WantError(t, status, v, 409, "repo_archived", "a move into an archived repository")

	archiveSet(w, branviltest.Repo, false)
	w.Want(200, "PATCH", keptPath, w.Mira, map[string]any{"title": "Changed"})
	w.Ticket("New")
}

func TestTheBoardAndThePatrolLeaveArchivedRepositoriesOut(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	w.Want(201, "POST", w.RepoPath()+"/tickets", w.Owner,
		map[string]any{"title": "Mine", "body": "@rowan look", "lane": "ready", "assignee": "rowan"})
	w.PushChange("topic", "a.txt", "a\n")
	pull := w.OpenPull("topic", []any{})
	w.Want(200, "PUT", w.RepoPath()+"/pulls/"+pull.At("number").String()+"/reviewers/rowan", w.Mira, nil)
	lists := []string{
		"/workspaces/" + branviltest.WS + "/board/cards?lane=ready&assignee=me",
		"/workspaces/" + branviltest.WS + "/tickets?mentions=me",
		"/pulls?involves=me&state=open",
	}
	listed := func(path string) int { return len(w.OK(path, w.Rowan).Items("items")) }
	want := func(n int) {
		t.Helper()
		for _, path := range lists {
			if got := listed(path); got != n {
				t.Errorf("%s lists %d, not %d", path, got, n)
			}
		}
	}
	want(1)
	archiveSet(w, branviltest.Repo, true)
	want(0)
	// The repository's own lists still show them.
	if got := listed(w.RepoPath() + "/pulls"); got != 1 {
		t.Errorf("the repository's pull requests: %d", got)
	}
	archiveSet(w, branviltest.Repo, false)
	want(1)
}
