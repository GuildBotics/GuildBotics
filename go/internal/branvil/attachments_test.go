package branvil_test

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/branvil/store"
)

// pngOf is a PNG's signature followed by bytes up to n in all.
func pngOf(n int) []byte {
	b := []byte("\x89PNG\r\n\x1a\n")
	for len(b) < n {
		b = append(b, 7)
	}
	return b
}

// rawResponse is a response with its headers and its bytes.
type rawResponse struct {
	status int
	header http.Header
	body   []byte
}

// json is the response's JSON body, nil when it is not JSON.
func (r rawResponse) json() branviltest.J {
	var v any
	_ = json.Unmarshal(r.body, &v)
	return branviltest.J{V: v}
}

// sendRaw sends method to url (relative to the server) with token as its
// Bearer token (none when empty), headers, and body as it is.
func sendRaw(t *testing.T, s *branviltest.Server, method, url, token string, headers map[string]string, body []byte) rawResponse {
	t.Helper()
	var payload io.Reader
	if body != nil {
		payload = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, s.URL+url, payload)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return rawResponse{resp.StatusCode, resp.Header, data}
}

// upload posts image as an attachment of the world's repository named name.
func upload(t *testing.T, s *branviltest.Server, token, name, contentType string, image []byte) rawResponse {
	t.Helper()
	return sendRaw(t, s, "POST", branvil.APIPrefix+"/repos/"+branviltest.Encode(branviltest.Repo)+"/attachments?name="+name,
		token, map[string]string{"Content-Type": contentType}, image)
}

func TestImagesAreKeptByTheirBytesAndServedAsTheyWereRead(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	// Larger than a JSON body may be, and said to be something else.
	image := pngOf(3 << 20)
	r := upload(t, w.Server, w.Mira, "screen.png", "image/svg+xml", image)
	a := r.json()
	if r.status != 201 {
		t.Fatalf("upload: %d %v", r.status, a)
	}
	id := a.S("id")
	if !strings.HasPrefix(id, "atc_") || a.S("name") != "screen.png" || a.S("media_type") != "image/png" ||
		a.N("size") != 3<<20 || a.S("url") != branvil.APIPrefix+"/repos/"+branviltest.Encode(branviltest.Repo)+"/attachments/"+id {
		t.Errorf("uploaded: %v", a)
	}
	got := sendRaw(t, w.Server, "GET", a.S("url"), w.Rowan, nil, nil)
	if got.status != 200 || got.header.Get("Content-Disposition") != "" || got.header.Get("Content-Type") != "image/png" ||
		!strings.Contains(got.header.Get("Cache-Control"), "immutable") || !bytes.Equal(got.body, image) {
		t.Errorf("served: %d %v (%d bytes)", got.status, got.header, len(got.body))
	}

	ascii := upload(t, w.Server, w.Mira, "report%25202026.csv", "text/csv", []byte("a,b"))
	file := sendRaw(t, w.Server, "GET", ascii.json().S("url"), w.Rowan, nil, nil)
	if got := file.header.Get("Content-Disposition"); got != "attachment; filename*=utf-8''report%25202026.csv" {
		t.Errorf("download name: %q", got)
	}

	// Each kind by its own signature; nothing else, SVG included.
	for _, c := range []struct{ bytes, kind string }{
		{"\xff\xd8\xff\xe0rest", "image/jpeg"},
		{"GIF89a....", "image/gif"},
		{"RIFF\x00\x00\x00\x00WEBPVP8 ", "image/webp"},
	} {
		r := upload(t, w.Server, w.Mira, "x", "application/octet-stream", []byte(c.bytes))
		if r.status != 201 || r.json().S("media_type") != c.kind {
			t.Errorf("%s: %d %v", c.kind, r.status, r.json())
		}
	}
	for _, b := range []string{"<html><script>alert(1)</script>", `<svg xmlns="http://www.w3.org/2000/svg"/>`, "plain text", ""} {
		const name = "資料 1.png"
		r := upload(t, w.Server, w.Mira, url.QueryEscape(name), "image/png", []byte(b))
		if r.status != 201 || r.json().S("media_type") != "application/octet-stream" {
			t.Fatalf("upload: %d %v", r.status, r.json())
		}
		file := sendRaw(t, w.Server, "GET", r.json().S("url"), w.Rowan, nil, nil)
		disposition, params, err := mime.ParseMediaType(file.header.Get("Content-Disposition"))
		if file.status != 200 || file.header.Get("Content-Type") != "application/octet-stream" ||
			err != nil || disposition != "attachment" || params["filename"] != name || string(file.body) != b {
			t.Errorf("download: %d %v %q", file.status, file.header, file.body)
		}
	}
	r = upload(t, w.Server, w.Mira, "big.png", "image/png", pngOf(10<<20+1))
	branviltest.WantError(t, r.status, r.json().V, 413, "too_large", "an image over the limit")
	if r := upload(t, w.Server, w.Mira, "max.png", "image/png", pngOf(10<<20)); r.status != 201 {
		t.Errorf("an image of the limit: %d %v", r.status, r.json())
	}
	// A name with a control character is refused; none is `image`.
	if r := upload(t, w.Server, w.Mira, "a%0Ab.png", "image/png", pngOf(16)); r.status != 400 {
		t.Errorf("a name with a control character: %d %v", r.status, r.json())
	}
	if r := upload(t, w.Server, w.Mira, "", "image/png", pngOf(16)); r.status != 201 || r.json().S("name") != "image" {
		t.Errorf("no name: %d %v", r.status, r.json())
	}
	// An upload is never replayed: its body is larger than a JSON body.
	r = sendRaw(t, w.Server, "POST", branvil.APIPrefix+"/repos/"+branviltest.Encode(branviltest.Repo)+"/attachments",
		w.Mira, map[string]string{"Idempotency-Key": "same"}, pngOf(2<<20))
	if r.status != 201 {
		t.Errorf("an upload with an Idempotency-Key: %d %v", r.status, r.json())
	}
}

func TestOnlyMembersWhoReadTheRepositoryGetItsAttachments(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	runner := w.Member(w.Owner, "runner1", "runner")
	if r := upload(t, w.Server, runner, "x.png", "image/png", pngOf(16)); r.status != 403 {
		t.Errorf("a runner uploaded: %d", r.status)
	}
	url := upload(t, w.Server, w.Mira, "x.png", "image/png", pngOf(16)).json().S("url")
	for _, c := range []struct {
		token string
		want  int
	}{{runner, 403}, {w.Owner, 200}, {"", 401}} {
		if r := sendRaw(t, w.Server, "GET", url, c.token, nil, nil); r.status != c.want {
			t.Errorf("GET as %q: %d, not %d", c.token, r.status, c.want)
		}
	}
	// The GUI's session reads it as an `<img>` does: a cookie, no CSRF.
	if r := sendRaw(t, w.Server, "GET", url, "", map[string]string{"Cookie": branviltest.SessionCookie}, nil); r.status != 200 {
		t.Errorf("GET with the session: %d", r.status)
	}
	// An attachment belongs to its repository only.
	w.Want(201, "POST", "/repos", w.Owner, map[string]any{"path": "acme/other"})
	elsewhere := strings.Replace(url, branviltest.Encode(branviltest.Repo), branviltest.Encode("acme/other"), 1)
	if r := sendRaw(t, w.Server, "GET", elsewhere, w.Mira, nil, nil); r.status != 404 {
		t.Errorf("another repository's: %d", r.status)
	}
}

func TestATicketListsTheAttachmentsItsBodyAndCommentsReferTo(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	var ids, urls []string
	for _, name := range []string{"one.png", "two.png", "three.png"} {
		a := upload(t, w.Server, w.Mira, name, "image/png", pngOf(16)).json()
		ids = append(ids, a.S("id"))
		urls = append(urls, a.S("url"))
	}
	tickets := w.RepoPath() + "/tickets"
	ticket := tickets + "/" + w.Want(201, "POST", tickets, w.Mira,
		map[string]any{"title": "Broken", "body": "![one](" + urls[0] + ")\nand " + w.URL + urls[1]}).S("key")
	comment := w.Want(201, "POST", ticket+"/comments", w.Rowan, map[string]any{
		"body": "again ![one](" + urls[0] + ") and ![three](" + urls[2] + ") and a missing atc_01JAAAAAAAAAAAAAAAAAAAAAAA",
	}).S("id")
	list := w.OK(ticket+"/attachments", w.Mira)
	var got [][2]any
	for _, i := range list.Items("items") {
		got = append(got, [2]any{i.S("id"), i.At("referenced_by").V})
	}
	want := [][2]any{
		{ids[0], []any{"body", comment}},
		{ids[1], []any{"body"}},
		{ids[2], []any{comment}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("referenced: %v, not %v", got, want)
	}
	first := list.At("items", 0)
	if first.S("name") != "one.png" || first.S("media_type") != "image/png" || first.N("size") != 16 ||
		first.S("url") != urls[0] || !list.Null("next_cursor") {
		t.Errorf("listed: %v", list)
	}
	// Pages of one.
	page := w.OK(ticket+"/attachments?limit=1", w.Mira)
	if page.S("items", 0, "id") != ids[0] {
		t.Errorf("first page: %v", page)
	}
	next := w.OK(ticket+"/attachments?limit=1&cursor="+page.S("next_cursor"), w.Mira)
	if next.S("items", 0, "id") != ids[1] {
		t.Errorf("second page: %v", next)
	}
	// Editing the comment changes what it refers to.
	w.Want(200, "PATCH", ticket+"/comments/"+comment, w.Rowan, map[string]any{"body": "no image"})
	list = w.OK(ticket+"/attachments", w.Mira)
	if len(list.Items("items")) != 2 || !reflect.DeepEqual(list.At("items", 0, "referenced_by").V, []any{"body"}) {
		t.Errorf("after the edit: %v", list)
	}
}

func TestAttachmentsNothingRefersToAreDeletedAfterTheirGrace(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	var urls []string
	for _, name := range []string{"body.png", "comment.png", "deleted.png", "loose.png", "fresh.png", "moved.png",
		"pull.png", "both.png", "dropped.png"} {
		urls = append(urls, upload(t, w.Server, w.Mira, name, "image/png", pngOf(16)).json().S("url"))
	}
	tickets := w.RepoPath() + "/tickets"
	ticket := tickets + "/" + w.Want(201, "POST", tickets, w.Mira,
		map[string]any{"title": "T", "body": "![a](" + urls[0] + ")"}).S("key")
	w.Want(201, "POST", ticket+"/comments", w.Mira, map[string]any{"body": "![b](" + urls[1] + ")"})
	gone := w.Want(201, "POST", ticket+"/comments", w.Mira, map[string]any{"body": "![c](" + urls[2] + ")"}).S("id")
	if status, v := w.Delete(ticket+"/comments/"+gone, w.Mira); status != 204 {
		t.Fatalf("deleting the comment: %d %v", status, v)
	}
	// A ticket moved to another repository of the workspace keeps its image.
	w.Want(201, "POST", "/repos", w.Owner, map[string]any{"path": "acme/other"})
	moved := w.Want(201, "POST", tickets, w.Mira, map[string]any{"title": "M", "body": "![m](" + urls[5] + ")"}).S("key")
	w.Want(200, "PUT", tickets+"/"+moved+"/repository", w.Mira, map[string]any{"repository": "acme/other"})
	// A ticket and a pull request refer to the last two. The ticket drops
	// both, and the pull request one of them.
	shared := tickets + "/" + w.Want(201, "POST", tickets, w.Mira,
		map[string]any{"title": "S", "body": urls[7] + " " + urls[8]}).S("key")
	w.PushChange("feature", "README.md", "changed\n")
	pull := w.PullPath(uint64(w.OpenPull("feature", nil).N("number")))
	w.Want(200, "PATCH", pull, w.Mira, map[string]any{"body": urls[6] + " " + urls[7] + " " + urls[8]})
	w.Want(200, "PATCH", shared, w.Mira, map[string]any{"body": "no image"})
	w.Want(200, "PATCH", pull, w.Mira, map[string]any{"body": urls[6] + " " + urls[7]})
	w.Server.Stop()
	// Age every upload but the fresh one past the grace, and leave a file that
	// has had no record for as long, and a new one.
	layout := branvil.Layout(w.Data)
	fresh := urls[4][strings.LastIndex(urls[4], "/")+1:]
	branviltest.EditRecords(t, layout.DB(), store.Attachments, func(a map[string]any) {
		if a["id"] != fresh {
			a["created_at"] = "2026-01-01T00:00:00.000Z"
		}
	})
	dir := layout.Attachments()
	for _, name := range []string{"atc_orphan", "atc_young"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(filepath.Join(dir, "atc_orphan"), old, old); err != nil {
		t.Fatal(err)
	}
	w.Restart()
	// The sweep at start.
	deadline := time.Now().Add(20 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(dir, "atc_orphan")); os.IsNotExist(err) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the start's sweep did not run")
		}
		time.Sleep(100 * time.Millisecond)
	}
	for i, c := range []struct {
		want int
		why  string
	}{
		{200, "the body refers to it"},
		{200, "a comment refers to it"},
		{404, "its comment is gone"},
		{404, "nothing refers to it"},
		{200, "within its grace"},
		{200, "a moved ticket refers to it"},
		{200, "only a pull request refers to it"},
		{200, "a pull request still refers to it"},
		{404, "the ticket and the pull request dropped it"},
	} {
		if r := sendRaw(t, w.Server, "GET", urls[i], w.Mira, nil, nil); r.status != c.want {
			t.Errorf("%s: %d, not %d", c.why, r.status, c.want)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "atc_young")); err != nil {
		t.Errorf("a new file without a record: %v", err)
	}
	w.Server.Stop()
	var kept []string
	for _, a := range branviltest.Records(t, layout.DB(), store.Attachments) {
		kept = append(kept, branviltest.J{V: a}.S("name"))
	}
	slices.Sort(kept)
	if want := []string{"body.png", "both.png", "comment.png", "fresh.png", "moved.png", "pull.png"}; !reflect.DeepEqual(kept, want) {
		t.Errorf("kept: %v, not %v", kept, want)
	}
	for _, u := range []string{urls[2], urls[3], urls[8]} {
		if _, err := os.Stat(filepath.Join(dir, u[strings.LastIndex(u, "/")+1:])); !os.IsNotExist(err) {
			t.Errorf("%s was not deleted: %v", u, err)
		}
	}
}
