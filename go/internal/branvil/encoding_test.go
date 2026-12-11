package branvil_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/branvil/store"
)

// The hub's serde_json keeps an object's members in their order
// (preserve_order): a comment's meta is kept and served in the client's
// order, with its values written as serde_json writes them; a repeated name
// in it keeps its first place and its last value. The comment's own fields
// are given once.
func TestACommentsMetaKeepsTheOrderOfItsMembers(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	w.Ticket("Meta")
	comments := branvil.APIPrefix + w.RepoPath() + "/tickets/1/comments"
	json := map[string]string{"Content-Type": "application/json"}
	sent := `{"body":"b","meta":{"routing":"suppress","kind":"test","n":{"z":2.50,"a":[1E2,"A"]},"routing":"show"}}`
	if r := sendRaw(t, w.Server, "POST", comments, w.Mira, json, []byte(sent)); r.status != 201 {
		t.Fatalf("POST: %d %s", r.status, r.body)
	}
	want := []byte(`"meta":{"routing":"show","kind":"test","n":{"z":2.5,"a":[100.0,"A"]}}`)
	if r := sendRaw(t, w.Server, "GET", comments, w.Mira, nil, nil); !bytes.Contains(r.body, want) {
		t.Errorf("comments %s\nwant %s", r.body, want)
	}
	twice := []byte(`{"body":"a","meta":null,"body":"b"}`)
	if r := sendRaw(t, w.Server, "POST", comments, w.Mira, json, twice); r.status != 400 || r.json().S("error", "code") != "invalid" {
		t.Errorf("a field given twice: %d %s", r.status, r.body)
	}
}

// A known path answers a method it does not have 405 with the methods it
// has, before any credential is read; a path written otherwise than a
// route is no endpoint.
func TestAKnownPathRefusesOtherMethodsAndAnUnknownPathIsNoEndpoint(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	for path, allow := range map[string]string{
		"/me":                                "GET,HEAD",
		w.RepoPath() + "/tickets/1/comments": "GET,HEAD,POST",
	} {
		r := sendRaw(t, w.Server, "PUT", branvil.APIPrefix+path, "", nil, nil)
		if r.status != 405 || r.header.Get("Allow") != allow || len(r.body) != 0 {
			t.Errorf("PUT %s: %d %v %q", path, r.status, r.header.Get("Allow"), r.body)
		}
	}
	// Paths match as they are written: no cleaning, no decoding of the
	// route's own words.
	for _, path := range []string{"/no-such-endpoint", "", "//me", "/m%65", "/me/", "/./me", "/repos/" + branviltest.Encode(branviltest.Repo) + "//tickets"} {
		r := sendRaw(t, w.Server, "GET", branvil.APIPrefix+path, w.Owner, nil, nil)
		if r.status != 404 || r.json().S("error", "code") != "not_found" {
			t.Errorf("GET %q: %d %s", path, r.status, r.body)
		}
	}
}

// Query strings are read as form_urlencoded reads them: "+" is a space, a
// malformed escape stays as it is, and bytes that are not UTF-8 become
// U+FFFD.
func TestQueryStringsAreReadAsFormURLEncoded(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	r := upload(t, w.Server, w.Mira, "a+b%zz%FF%FE.png;x", "image/png", pngOf(64))
	if r.status != 201 || r.json().S("name") != "a b%zz��.png;x" {
		t.Errorf("upload: %d %s", r.status, r.body)
	}
}

// A path value that is not UTF-8 names no path.
func TestAPathValueThatIsNotUTF8NamesNoPath(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	for _, path := range []string{"/workspaces/%FF", "/repos/acme%2F%FF/pulls", "/members/%FF/tokens"} {
		status, body := w.Get(path, w.Owner)
		branviltest.WantError(t, status, body, 404, "not_found", path)
	}
}

// Numbers are read as Rust's FromStr reads them: one leading "+" is allowed.
func TestANumberMayHaveALeadingPlus(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	w.PushChange("feature", "f.txt", "f\n")
	w.OpenPull("feature", []any{})
	w.Want(200, "GET", w.RepoPath()+"/pulls/+1", w.Mira, nil)
	w.Want(200, "GET", w.RepoPath()+"/pulls?limit=%2B5", w.Mira, nil)
	for _, path := range []string{"/pulls/++1", "/pulls/+0"} {
		status, body := w.Get(w.RepoPath()+path, w.Mira)
		branviltest.WantError(t, status, body, 404, "not_found", path)
	}
}

// A JSON body is refused from serde_json's recursion limit on: 128 nested
// arrays and objects.
func TestAJSONBodyIsRefusedFromSerdesRecursionLimit(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	w.Ticket("Deep")
	comments := branvil.APIPrefix + w.RepoPath() + "/tickets/1/comments"
	for depth, status := range map[int]int{127: 201, 128: 400} {
		arrays := depth - 2
		body := `{"body":"b","meta":{"a":` + strings.Repeat("[", arrays) + strings.Repeat("]", arrays) + `}}`
		if r := sendRaw(t, w.Server, "POST", comments, w.Mira, map[string]string{"Content-Type": "application/json"}, []byte(body)); r.status != status || status == 400 && r.json().S("error", "code") != "invalid" {
			t.Errorf("depth %d: %d %s", depth, r.status, r.body)
		}
	}
}

// An idempotency record hashes the path below /api/v1 and the body, as the
// Rust service does, so a retry after the move replays the first answer.
func TestAnIdempotencyRecordHashesThePathBelowTheAPIAndTheBody(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	path, body := w.RepoPath()+"/tickets", []byte(`{"title":"Once"}`)
	if r := sendRaw(t, w.Server, "POST", branvil.APIPrefix+path, w.Mira, map[string]string{"Content-Type": "application/json", "Idempotency-Key": "k1"}, body); r.status != 201 {
		t.Fatalf("POST: %d %s", r.status, r.body)
	}
	w.Stop()
	sum := sha256.Sum256(append(append([]byte(path), 0), body...))
	records := branviltest.Records(t, branvil.Layout(w.Data).DB(), store.Idempotency)
	if len(records) != 1 || records[0].(map[string]any)["body_hash"] != hex.EncodeToString(sum[:]) {
		t.Errorf("records %v", records)
	}
}
