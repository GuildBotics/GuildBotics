package branvil_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/loopbackauth"
)

// tokenSecret is the secret of `bvt_<id>_<secret>`; the secret is
// base64url and may itself contain `_`.
func tokenSecret(t *testing.T, token string) string {
	t.Helper()
	parts := strings.SplitN(token, "_", 3)
	if len(parts) != 3 {
		t.Fatalf("not a token: %q", token)
	}
	return parts[2]
}

func TestARevokedTokenNoLongerOpensTheApiOrGit(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	issued := w.Want(201, "POST", "/members/mira/tokens", w.Mira, map[string]any{"label": "laptop"})
	token := issued.S("token")
	w.Want(200, "GET", "/me", token, nil)
	remote := w.URL + "/git/" + branviltest.Repo + ".git"
	if _, err := branviltest.GitHTTP(t, w.Work, "mira", token, "ls-remote", remote); err != nil {
		t.Fatalf("Git with the issued token: %v", err)
	}
	// Keep the issued ID, but use the secret of another valid token.
	wrong := strings.TrimSuffix(token, tokenSecret(t, token)) + tokenSecret(t, w.Rowan)
	if status, _ := w.Get("/me", wrong); status != 401 {
		t.Errorf("wrong secret at the API: %d", status)
	}
	if _, err := branviltest.GitHTTP(t, w.Work, "mira", wrong, "ls-remote", remote); err == nil {
		t.Error("Git accepted a different secret for the issued ID")
	}
	// Another member cannot revoke it; mira can.
	if status, v := w.Delete("/members/mira/tokens/"+issued.S("id"), w.Rowan); status != 403 {
		t.Errorf("rowan revokes mira's token: %d %v", status, v)
	}
	if status, v := w.Delete("/members/mira/tokens/"+issued.S("id"), w.Mira); status != 204 {
		t.Errorf("mira revokes her token: %d %v", status, v)
	}
	status, v := w.Get("/me", token)
	branviltest.WantError(t, status, v, 401, "unauthorized", "the revoked token")
	if _, err := branviltest.GitHTTP(t, w.Work, "mira", token, "ls-remote", remote); err == nil {
		t.Error("Git accepted the revoked token")
	}
	// Only the hash is listed; the token text never comes back.
	list, err := json.Marshal(w.OK("/members/mira/tokens", w.Mira).V)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(list, []byte(token)) || bytes.Contains(list, []byte(tokenSecret(t, token))) {
		t.Errorf("the list holds the token: %s", list)
	}
	// The other tokens of mira still work.
	w.Want(200, "GET", "/me", w.Mira, nil)

	// An Idempotency-Key does not make the service keep a token's text: a
	// repeated request issues another token, and the database never holds one.
	issue := func() string {
		return sendRaw(t, w.Server, "POST", branvil.APIPrefix+"/members/mira/tokens", w.Mira,
			map[string]string{"Idempotency-Key": "token-1", "Content-Type": "application/json"},
			[]byte(`{"label":"again"}`)).json().S("token")
	}
	a, b := issue(), issue()
	if a == b {
		t.Errorf("a repeated request returned the same token: %q", a)
	}
	db, err := os.ReadFile(branvil.Layout(w.Data).DB())
	if err != nil {
		t.Fatal(err)
	}
	for _, issued := range []string{a, b, token} {
		if bytes.Contains(db, []byte(tokenSecret(t, issued))) {
			t.Error("a token secret is in the database")
		}
	}
}

// All registered methods, not a hand-picked sample of the API. The host
// checks Host and Origin.
func TestClassifiedRoutesEnforceCredentials(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	// Smart HTTP and the receive hooks are routed outside the JSON API.
	for _, r := range []struct{ method, path string }{
		{http.MethodGet, "/git/acme/demo.git/info/refs?service=git-upload-pack"},
		{http.MethodPost, "/git/acme/demo.git/git-upload-pack"},
	} {
		for _, headers := range []map[string]string{nil, {"Authorization": "Basic invalid-test-value"}} {
			resp := sendRaw(t, w.Server, r.method, r.path, "", headers, nil)
			if resp.status != http.StatusUnauthorized || !strings.HasPrefix(resp.header.Get("WWW-Authenticate"), "Basic ") {
				t.Errorf("%s %s: expected a Basic challenge, got %d", r.method, r.path, resp.status)
			}
		}
	}
	type route struct{ method, path string }
	seen := map[route]bool{}
	for _, r := range w.Service.RouteInventory() {
		if seen[route{r.Method, r.Path}] {
			t.Errorf("duplicate %s %s", r.Method, r.Path)
		}
		seen[route{r.Method, r.Path}] = true
		parts := strings.Split(r.Path, "/")
		for i, part := range parts {
			if strings.HasPrefix(part, "{") {
				parts[i] = "1"
			}
		}
		path := strings.Join(parts, "/")
		methods := []string{r.Method}
		switch r.Method {
		case "":
			methods = []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS", "TRACE", "CONNECT"}
		case "GET":
			methods = []string{"GET", "HEAD"}
		}
		for _, method := range methods {
			request := func(headers map[string]string) rawResponse {
				headers["Content-Type"] = "application/json"
				return sendRaw(t, w.Server, method, path, "", headers,
					[]byte(`{"repo":"missing","member":"missing","updates":[]}`))
			}
			session := r.Auth == loopbackauth.OwnerSession || r.Auth == loopbackauth.MemberSession
			if session && method != "GET" && method != "HEAD" {
				resp := request(map[string]string{"Cookie": branviltest.SessionCookie})
				if resp.status != 403 || resp.json().S("error", "code") != "csrf_mismatch" {
					t.Errorf("%s %s with a session and no CSRF value: %d %s", method, path, resp.status, resp.body)
				}
			}
			if session || r.Auth == loopbackauth.Session {
				for _, headers := range []map[string]string{{}, {"Authorization": "Bearer unknown-test-token"}} {
					if resp := request(headers); resp.status != 401 {
						t.Errorf("%s %s with %v: %d %s", method, path, headers, resp.status, resp.body)
					}
				}
			}
		}
	}
}

func TestMemberKindsDecideWhatAMemberMayDo(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	// An agent reads and works in every workspace's repositories.
	w.Post("/workspaces", w.Owner, map[string]any{"name": "beta"})
	w.Want(201, "POST", "/repos", w.Owner, map[string]any{"path": "beta/x"})
	beta := "/repos/" + branviltest.Encode("beta/x")
	w.Want(200, "GET", beta, w.Mira, nil)
	for _, c := range []struct {
		name   string
		status int
		code   string
	}{{"branvil", 400, "invalid"}, {"two words", 400, "invalid"}, {"mira", 409, "conflict"}} {
		status, v := w.Post("/members", w.Owner, map[string]any{"name": c.name, "kind": "agent"})
		branviltest.WantError(t, status, v, c.status, c.code, c.name)
	}
	status, v := w.Delete("/members/mira/tokens/tok_unknown", w.Owner)
	branviltest.WantError(t, status, v, 404, "not_found", "unknown token record")
	w.Want(201, "POST", beta+"/tickets", w.Mira, map[string]any{"title": "x"})
	if repos := w.OK("/repos", w.Mira); len(repos.Items("items")) != 2 {
		t.Errorf("mira's repositories: %v", repos)
	}
	remote := w.URL + "/git/beta/x.git"
	if _, err := branviltest.GitHTTP(t, w.Work, "mira", w.Mira, "ls-remote", remote); err != nil {
		t.Fatalf("an agent reads Git refs in another workspace: %v", err)
	}
	// A runner uses the runner API only.
	runner := w.Member(w.Owner, "runner1", "runner")
	for _, path := range []string{"/repos", "/workspaces", "/pulls?involves=me", "/events"} {
		if status, v := w.Get(path, runner); status != 403 {
			t.Errorf("a runner reads %s: %d %v", path, status, v)
		}
	}
	if _, err := branviltest.GitHTTP(t, w.Work, "runner1", runner, "ls-remote", remote); err == nil {
		t.Error("a runner reads Git refs")
	}
	// Owner-only endpoints refuse an agent.
	for _, path := range []string{"/members", "/admin/diagnostics"} {
		if status, v := w.Get(path, w.Mira); status != 403 {
			t.Errorf("an agent reads %s: %d %v", path, status, v)
		}
	}
	for _, entry := range []struct {
		path string
		body any
	}{
		{w.RepoPath() + "/upstream", upstreamSetting()},
		{"/members/mira/accounts/github", map[string]string{"token": "t"}},
	} {
		w.Want(403, "PUT", entry.path, w.Mira, entry.body)
	}
	dest := filepath.Join(w.Dir, "backup")
	status, v = w.Post("/admin/backup", w.Mira, map[string]any{"to": dest})
	branviltest.WantError(t, status, v, http.StatusForbidden, "forbidden", "an agent requests a backup")
	if _, err := os.Lstat(dest); !os.IsNotExist(err) {
		t.Errorf("backup destination after refusal: %v", err)
	}
	repo := w.OK(beta, w.Mira)
	for _, c := range []struct {
		path string
		body map[string]any
	}{{"/workspaces", map[string]any{"name": "gamma"}}, {"/repos", map[string]any{"path": "beta/y"}}} {
		if status, v := w.Post(c.path, w.Mira, c.body); status != 403 {
			t.Errorf("an agent creates %s: %d %v", c.path, status, v)
		}
	}
	if status, v := w.Patch(beta, w.Mira, map[string]any{"revision": repo.N("revision"), "labels": []string{"x"}}); status != 403 {
		t.Errorf("an agent changes a repository: %d %v", status, v)
	}
	// There is no second owner.
	for _, kind := range []string{"owner", "human"} {
		if status, v := w.Post("/members", w.Owner, map[string]any{"name": "second", "kind": kind}); status != 400 {
			t.Errorf("%s: %d %v", kind, status, v)
		}
	}
	// The owner's GUI session lists members; an agent's token does not.
	if status, v := w.Do(sessionRequest(t, w.Server, "GET", "/members", "", "")); status != 200 {
		t.Errorf("the owner's session lists members: %d %v", status, v)
	}
}

func TestTheCodeHostDoesNotServeApplicationPages(t *testing.T) {
	t.Parallel()
	data := filepath.Join(t.TempDir(), "data")
	branviltest.Initialize(t, data, "alice")
	s := branviltest.Start(t, data, &branvil.MemoryVault{})
	for _, route := range []struct {
		path   string
		status int
	}{
		{"/workspaces/acme/repos/demo/tickets/1", http.StatusNotFound},
		{"/-/hooks/pre-receive", http.StatusMethodNotAllowed},
		{"/-/hooks/other", http.StatusNotFound},
	} {
		if resp := sendRaw(t, s, http.MethodGet, route.path, "", nil, nil); resp.status != route.status {
			t.Errorf("GET %s: got %d, want %d", route.path, resp.status, route.status)
		}
	}
}
