package branvil_test

import (
	"bytes"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
)

// A token's use is recorded (`last_used_at`) without the request waiting
// for it; the record appears shortly after.
func TestTokenUseIsRecorded(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	issued := w.Want(201, "POST", "/members/mira/tokens", w.Mira, map[string]any{"label": "probe"})
	w.Want(200, "GET", "/me", issued.S("token"), nil)
	deadline := time.Now().Add(2 * time.Second)
	for {
		list := w.OK("/members/mira/tokens", w.Mira)
		i := slices.IndexFunc(list.Items("items"), func(t branviltest.J) bool { return t.S("id") == issued.S("id") })
		if i < 0 {
			t.Fatalf("the token is not listed: %v", list)
		}
		if list.S("items", i, "last_used_at") != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("last_used_at was never recorded")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// sessionRequest is a request with the host's browser session, and csrf as
// its CSRF header unless empty.
func sessionRequest(t *testing.T, s *branviltest.Server, method, path, csrf, body string) *http.Request {
	t.Helper()
	req, err := http.NewRequest(method, s.URL+branvil.APIPrefix+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Cookie", branviltest.SessionCookie)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if csrf != "" {
		req.Header.Set("x-guildbotics-csrf", csrf)
	}
	return req
}

// The host authenticates the owner: its browser session (with its CSRF
// value on writes) and its owner token. Branvil keeps no session of its own.
func TestTheHostsSessionAndOwnerTokenIdentifyTheOwner(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	status, v := w.Do(sessionRequest(t, w.Server, "GET", "/session", "", ""))
	session := branviltest.J{V: v}
	if status != 200 || session.S("me", "name") != "alice" || session.S("me", "kind") != "owner" ||
		session.S("csrf") != branviltest.SessionCSRF {
		t.Errorf("the session: %d %v", status, v)
	}
	if status, _ := w.Get("/session", "unknown"); status != 401 {
		t.Errorf("an unknown token's session: %d", status)
	}
	// There is no entry of Branvil's own.
	for _, path := range []string{"/session", "/session/links"} {
		if status, _ := w.Post(path, w.Owner, map[string]any{"code": "x"}); status != 404 && status != 405 {
			t.Errorf("POST %s: %d", path, status)
		}
	}
	// Only the owner's token is the host's; an agent's token stays its own.
	if got := w.OK("/me", w.Owner).S("name"); got != "alice" {
		t.Errorf("the owner's token is %s", got)
	}
	if got := w.OK("/me", w.Mira).S("name"); got != "mira" {
		t.Errorf("mira's token is %s", got)
	}
	path := w.RepoPath() + "/tickets"
	for _, sent := range []string{"", "wrong"} {
		status, v := w.Do(sessionRequest(t, w.Server, "POST", path, sent, `{"title":"x"}`))
		branviltest.WantError(t, status, v, 403, "csrf_mismatch", "CSRF "+sent)
	}
	status, v = w.Do(sessionRequest(t, w.Server, "POST", path, branviltest.SessionCSRF, `{"title":"from the browser"}`))
	if status != 201 || (branviltest.J{V: v}).S("author") != "alice" {
		t.Errorf("a ticket from the browser: %d %v", status, v)
	}
}

func TestAMemberIsReadByTheOwnerOrItself(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	runner := w.Member(w.Owner, "runner1", "runner")
	for _, c := range []struct{ token, name string }{
		{w.Owner, "mira"}, {w.Owner, "alice"}, {w.Mira, "mira"}, {w.Mira, "MIRA"}, {runner, "runner1"},
	} {
		v := w.OK("/members/"+c.name, c.token)
		if _, isArray := v.At("accounts").V.([]any); !strings.EqualFold(v.S("name"), c.name) || !isArray {
			t.Errorf("%s: %v", c.name, v)
		}
	}
	if kind := w.OK("/members/alice", w.Owner).S("kind"); kind != "owner" {
		t.Errorf("alice is %s", kind)
	}
	// Another member, known or not, is the owner's to read.
	for _, name := range []string{"rowan", "alice", "nobody"} {
		if status, _ := w.Get("/members/"+name, w.Mira); status != 403 {
			t.Errorf("mira read %s: %d", name, status)
		}
	}
	status, v := w.Get("/members/nobody", w.Owner)
	branviltest.WantError(t, status, v, 404, "not_found", "an unknown member")
}

// putAvatar puts body as name's picture with token.
func putAvatar(t *testing.T, s *branviltest.Server, token, name string, body []byte) rawResponse {
	t.Helper()
	return sendRaw(t, s, "PUT", branvil.APIPrefix+"/members/"+name+"/avatar", token,
		map[string]string{"Content-Type": "application/octet-stream"}, body)
}

func TestAMemberHasOnePictureSetByTheOwnerOrItself(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	png := []byte("\x89PNG\r\n\x1a\nrest of a png")
	gif := []byte("GIF89a and so on")
	if !w.OK("/members/mira", w.Owner).Null("avatar_url") {
		t.Error("a new member has a picture")
	}

	// The owner sets an agent's; its address names the picture's version.
	r := putAvatar(t, w.Server, w.Owner, "mira", png)
	url := r.json().S("avatar_url")
	if r.status != 200 || !strings.HasPrefix(url, "/api/v1/members/mira/avatar?v=") {
		t.Fatalf("the owner set it: %d %v", r.status, r.json())
	}
	got := sendRaw(t, w.Server, "GET", url, w.Rowan, nil, nil)
	if got.status != 200 || got.header.Get("Content-Type") != "image/png" || !bytes.Equal(got.body, png) {
		t.Errorf("served: %d %v %q", got.status, got.header, got.body)
	}
	// The same picture again keeps the address; another changes it.
	if again := putAvatar(t, w.Server, w.Owner, "mira", png).json().S("avatar_url"); again != url {
		t.Errorf("the same picture moved to %s from %s", again, url)
	}
	r = putAvatar(t, w.Server, w.Mira, "mira", gif)
	if r.status != 200 || r.json().S("avatar_url") == url {
		t.Errorf("mira set another: %d %v", r.status, r.json())
	}
	if got := sendRaw(t, w.Server, "GET", branvil.APIPrefix+"/members/mira/avatar", w.Owner, nil, nil); got.header.Get("Content-Type") != "image/gif" {
		t.Errorf("served: %d %v", got.status, got.header)
	}

	// Another member's is not an agent's to set; what is no picture, or too
	// large, is refused.
	if r := putAvatar(t, w.Server, w.Mira, "rowan", png); r.status != 403 {
		t.Errorf("mira set rowan's: %d", r.status)
	}
	if r := putAvatar(t, w.Server, w.Owner, "mira", []byte("<svg onload=alert(1)>")); r.status != 400 {
		t.Errorf("an SVG: %d %v", r.status, r.json())
	}
	big := append(slices.Clone(png), make([]byte, 4<<20+1-len(png))...)
	r = putAvatar(t, w.Server, w.Owner, "mira", big)
	branviltest.WantError(t, r.status, r.json().V, 413, "too_large", "a picture over the limit")

	// Removed, it is gone.
	removed := w.Want(200, "DELETE", "/members/mira/avatar", w.Mira, nil)
	if !removed.Null("avatar_url") {
		t.Errorf("removed: %v", removed)
	}
	if status, _ := w.Get("/members/mira/avatar", w.Owner); status != 404 {
		t.Errorf("a removed picture: %d", status)
	}
}

// tokenLabels are the labels of name's tokens as listed to token.
func tokenLabels(w *branviltest.World, token, name string) []string {
	labels := []string{}
	for _, t := range w.OK("/members/"+name+"/tokens", token).Items("items") {
		labels = append(labels, t.S("label"))
	}
	return labels
}

func TestReplacingALabelLeavesOneTokenOfItAndReservedLabelsAreRefused(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	issue := func(replace bool) branviltest.J {
		return w.Want(201, "POST", "/members/rowan/tokens", w.Owner, map[string]any{"label": "desk", "replace": replace})
	}
	first, second, replaced := issue(false), issue(false), issue(true)
	if replaced.S("label") != "desk" {
		t.Errorf("replaced: %v", replaced)
	}
	again := issue(true)
	listed := tokenLabels(w, w.Owner, "rowan")
	slices.Sort(listed)
	if !slices.Equal(listed, []string{"desk", "test"}) {
		t.Errorf("rowan's labels: %v", listed)
	}
	for _, old := range []branviltest.J{first, second, replaced} {
		if status, _ := w.Get("/me", old.S("token")); status != 401 {
			t.Errorf("a replaced token: %d", status)
		}
	}
	w.Want(200, "GET", "/me", again.S("token"), nil)
	// Other labels are untouched.
	w.Want(200, "GET", "/me", w.Rowan, nil)
	// The label Branvil issues itself, by anyone, with or without replace.
	for _, c := range []struct{ token, name string }{{w.Owner, "alice"}, {w.Owner, "rowan"}, {w.Rowan, "rowan"}} {
		for _, replace := range []bool{false, true} {
			status, v := w.Post("/members/"+c.name+"/tokens", c.token, map[string]any{"label": "auto", "replace": replace})
			branviltest.WantError(t, status, v, 400, "invalid", c.name)
		}
	}
	w.Want(200, "GET", "/me", w.Owner, nil)
	// The world issues alice no token of her own.
	if got := tokenLabels(w, w.Owner, "alice"); len(got) != 0 {
		t.Errorf("alice's labels: %v", got)
	}
}
