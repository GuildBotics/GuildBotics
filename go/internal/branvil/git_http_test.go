package branvil_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/runner/ci"
)

func TestSmartHTTPCloneFetchAndPushRequireTheMembersToken(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	clones := t.TempDir()
	remote := w.URL + "/git/ACME/DEMO.git"
	if out, err := branviltest.GitHTTP(t, clones, "rowan", w.Rowan, "clone", "-q", remote, "rowan"); err != nil {
		t.Fatalf("clone: %v %s", err, out)
	}
	if _, err := os.Stat(filepath.Join(clones, "rowan", "README.md")); err != nil {
		t.Fatal(err)
	}
	runner := w.Member(w.Owner, "builder", "runner")
	advertise := w.URL + "/git/acme/demo.git/info/refs?service=git-upload-pack"
	for _, c := range []struct {
		member, token string
		status        int
	}{{"", "", 401}, {"rowan", "bvt_invalid", 401}, {"mira", w.Rowan, 401}, {"builder", runner, 403}} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, advertise, nil)
		if err != nil {
			t.Fatal(err)
		}
		if c.member != "" {
			req.SetBasicAuth(c.member, c.token)
		}
		if status, _ := w.Do(req); status != c.status {
			t.Errorf("advertisement for %q: got %d, want %d", c.member, status, c.status)
		}
	}
	for path, want := range map[string]int{
		"/git/acme/demo": 404, "/git/acme/demo.git/info/refs": 403, "/git/acme/demo.git/objects/info/packs": 404,
		"/git/acme/missing.git/info/refs?service=git-upload-pack": 404,
	} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, w.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.SetBasicAuth("rowan", w.Rowan)
		if status, _ := w.Do(req); status != want {
			t.Errorf("%s got %d, want %d", path, status, want)
		}
	}
	work := filepath.Join(clones, "rowan")
	for _, args := range [][]string{{"checkout", "-qb", "feature"}, {"commit", "--allow-empty", "-qm", "feature"}} {
		if out, err := branviltest.Git(t, work, args...); err != nil {
			t.Fatalf("%v: %v %s", args, err, out)
		}
	}
	if out, err := branviltest.GitHTTP(t, work, "rowan", w.FixtureToken("rowan", "push"), "push", "-q", "origin", "feature"); err != nil {
		t.Fatalf("agent push: %v %s", err, out)
	}
	sha, err := branviltest.Git(t, work, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if got := w.OK(w.RepoPath()+"/branches/feature", w.Mira).S("sha"); got != sha {
		t.Fatalf("feature at %s, want %s", got, sha)
	}
	if out, err := branviltest.GitHTTP(t, w.Work, "mira", w.Mira, "fetch", "-q", remote, "feature"); err != nil {
		t.Fatalf("fetch: %v %s", err, out)
	}
	if got := w.Git("rev-parse", "FETCH_HEAD"); got != sha {
		t.Errorf("fetched %s, want %s", got, sha)
	}
}

func TestProtectedBranchesAndInternalRefsRefusePushes(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	remote := w.URL + "/git/acme/demo.git"
	ownerToken := w.FixtureToken("alice", "push")
	sha := w.PushChange("feature", "f.txt", "one\n")
	w.Want(200, "PATCH", w.RepoPath(), w.Owner, map[string]any{"protected_branches": []string{"stable"}, "revision": 2})
	for _, c := range []struct{ user, token, ref, reason string }{
		{"alice", ownerToken, "+HEAD:main", "protected"},
		{"alice", ownerToken, ":main", "protected"},
		{"alice", ownerToken, "HEAD:refs/heads/stable", "protected"},
		{"alice", ownerToken, "HEAD:refs/branvil/verified/" + sha, "hidden ref"},
		{"rowan", w.FixtureToken("rowan", "push"), "HEAD:refs/pull/1/head", "branch or tag"},
		{"rowan", w.FixtureToken("rowan", "push"), "HEAD:refs/heads/stable", "protected"},
	} {
		out, err := branviltest.GitHTTP(t, w.Work, c.user, c.token, "push", remote, c.ref)
		if err == nil || !strings.Contains(out, c.reason) {
			t.Errorf("push %s should be refused (%s): %v %s", c.ref, c.reason, err, out)
		}
	}
}

func TestSmartHTTPUsesServiceHooksAndOneSlotOfEachKind(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, func(data string) {
		if err := os.WriteFile(branvil.Layout(data).ConfigFile(), []byte("[limits]\ngit_http_concurrency=1\ngit_concurrency=1\ngit_http_timeout_secs=10\ngit_push_max_mib=1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	bare := branvil.Layout(w.Data).RepoDir(branviltest.Repo)
	hooks := filepath.Join(bare, "hooks")
	if err := os.MkdirAll(hooks, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"pre-receive", "post-receive"} {
		script := []byte("#!/bin/sh\necho wrong-hook-ran >&2\nexit 1\n")
		if err := os.WriteFile(filepath.Join(hooks, name), script, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := branviltest.Git(t, bare, "config", "core.hooksPath", hooks); err != nil {
		t.Fatalf("set local hook: %v %s", err, out)
	}
	sha := w.PushChange("feature", "f.txt", "one")
	if got := w.OK(w.RepoPath()+"/branches/feature", w.Mira).S("sha"); got != sha {
		t.Fatalf("pushed %s, found %s", sha, got)
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, w.URL+"/git/acme/demo.git/git-receive-pack", strings.NewReader(strings.Repeat("x", (1<<20)+1)))
	if err != nil {
		t.Fatal(err)
	}
	request.ContentLength = -1
	request.SetBasicAuth("mira", w.FixtureToken("mira", "push"))
	if status, _ := w.Do(request); status != 413 {
		t.Errorf("oversized chunked push: got %d", status)
	}
}

func TestHookCallbacksRequireTheProcessSecret(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	for _, name := range []string{"pre-receive", "post-receive"} {
		for _, header := range []map[string]string{nil, {"X-Branvil-Hook": "fixture-wrong"}} {
			resp := sendRaw(t, w.Server, http.MethodPost, "/-/hooks/"+name, w.Owner, header, []byte("{}"))
			if resp.status != http.StatusForbidden || resp.json().S("error", "message") != "Bad hook secret." {
				t.Errorf("%s: expected a forbidden hook error, got %d %s", name, resp.status, resp.body)
			}
		}
	}
}

// Git derives its command deadline after acquiring a permit. Act there
// so the request ends before Start without racing the permit select.
type onDeadline struct {
	context.Context
	action func()
}

func (c onDeadline) Deadline() (time.Time, bool) {
	c.action()
	return c.Context.Deadline()
}

// Give only the handler under test a removable Git executable. Background
// jobs in the world keep their own Git and cannot race the error check.
func checkGitStart(t *testing.T, w *branviltest.World, req *http.Request, command string, beforeStart func(context.Context, func()) context.Context) {
	t.Helper()
	git := filepath.Join(t.TempDir(), "git")
	if err := os.Symlink(branviltest.GitPath(t), git); err != nil {
		t.Fatal(err)
	}
	app := branvil.NewApp(w.Service.Config, w.URL, w.Service.Store, w.Vault, git)
	defer app.Close()
	handler := app.Handler()
	var logged bytes.Buffer
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelError})))
	read := func(ctx context.Context, action func()) int {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req.WithContext(beforeStart(ctx, sync.OnceFunc(action))))
		return rec.Code
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if status := read(ctx, cancel); status != http.StatusServiceUnavailable || logged.Len() != 0 {
		t.Fatalf("expected 503 without errors, got %d, log: %s", status, logged.String())
	}
	remove := func() {
		if err := os.Remove(git); err != nil {
			t.Fatal(err)
		}
	}
	if status := read(t.Context(), remove); status != http.StatusInternalServerError || !strings.Contains(logged.String(), "cannot start "+command+":") {
		t.Fatalf("expected 500 and a Git startup error, got %d, log: %s", status, logged.String())
	}
}

func TestBranchReadGitStartErrors(t *testing.T) {
	w := branviltest.NewWorld(t, nil)
	req := httptest.NewRequest(http.MethodGet, w.URL+branvil.APIPrefix+w.RepoPath()+"/branches/main", nil)
	req.Header.Set("Authorization", "Bearer "+w.Mira)
	checkGitStart(t, w, req, "git", func(ctx context.Context, action func()) context.Context {
		return onDeadline{ctx, action}
	})
}

// Run the action when for-each-ref releases its timeout context, before
// pack-objects starts. Hide the underlying cancelCtx so context.WithTimeout
// registers through AfterFunc.
type afterRefs struct {
	context.Context
	action func()
}

func (c afterRefs) Value(any) any { return nil }

func (c afterRefs) AfterFunc(f func()) func() bool {
	stop := context.AfterFunc(c.Context, f)
	return func() bool {
		stopped := stop()
		c.action()
		return stopped
	}
}

func TestSourceGitStartErrors(t *testing.T) {
	w := branviltest.NewWorld(t, nil)
	runner := branviltest.NewRunner(w, "builder")
	w.PushChange("feature", ciPipelineFile, branviltest.Pipeline("test"))
	w.OpenPull("feature", []any{})
	claim := runner.NextClaim()
	url := w.URL + branvil.APIPrefix + "/runner/attempts/" + claim.S("attempt_id") + "/source"
	req := httptest.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("Authorization", "Bearer "+runner.Token)
	req.Header.Set(ci.LeaseHeader, claim.S("lease"))
	checkGitStart(t, w, req, "git pack-objects", func(ctx context.Context, action func()) context.Context {
		return afterRefs{ctx, action}
	})
}

func TestOnlyInternalGitCredentialsPush(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	remote := w.URL + "/git/acme/demo.git"
	for _, name := range []string{"alice", "rowan"} {
		generic := w.Want(201, "POST", "/members/"+name+"/tokens", w.Owner, map[string]any{"label": branvil.GitTokenLabel}).S("token")
		if out, err := branviltest.GitHTTP(t, w.Work, name, generic, "push", remote, "HEAD:refs/heads/direct"); err == nil || !strings.Contains(out, "guildbotics member git") {
			t.Fatalf("generic push: %v %s", err, out)
		}
	}
	agent := w.Service.Agent(branviltest.WS, "rowan", "Rowan", map[string]string{"rowan": "Rowan"})
	defer agent.Close()
	c, err := agent.GitCredential(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if out, err := branviltest.GitHTTP(t, w.Work, c.Username(), c.Password(), "push", remote, "HEAD:refs/heads/internal"); err != nil {
		t.Fatalf("member git: %v %s", err, out)
	}
	w.Member(w.Owner, "builder", "runner")
	w.Want(403, "POST", "/members/builder/tokens", w.Owner, map[string]any{"label": "runner-join"})
}

func TestGitHTTPFailure(t *testing.T) {
	w := branviltest.NewWorld(t, nil)
	log := captureServiceLog(t)
	git := filepath.Join(t.TempDir(), "git")
	if err := os.WriteFile(git, []byte("#!/bin/sh\necho 'fatal: invalid repository' >&2\nexec sleep 30\n"), 0700); err != nil {
		t.Fatal(err)
	}
	cfg := *w.Service.Config
	cfg.Limits.GitHTTPTimeoutSecs = 1
	app := branvil.NewApp(&cfg, w.URL, w.Service.Store, w.Vault, git)
	defer app.Close()
	req := httptest.NewRequest("GET", w.URL+"/git/acme/demo.git/info/refs?service=git-upload-pack", nil)
	req.SetBasicAuth("rowan", w.Rowan)
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, req)
	if rec.Code != 503 || !strings.Contains(log.String(), "invalid repository") || !strings.Contains(log.String(), "timed out") {
		t.Errorf("%d %s", rec.Code, log.String())
	}
}

func TestGitComparisonFailures(t *testing.T) {
	log := captureServiceLog(t)
	w, a, _ := agentFixture(t)
	head := w.PushChange("feature", "f.txt", "change")
	pull := agentResult[branvil.AgentPullCreated](t)(a.CreatePull(t.Context(), agentRepo, branvil.NewPull{Head: "feature", Title: "Checked"})).View
	git := filepath.Join(t.TempDir(), "git")
	script := `#!/bin/sh
case "$3 $4" in
  'merge-base --is-ancestor'|'rev-list --count')
    echo "fatal: missing object $5" >&2
    exit 128 ;;
esac
exec "` + branviltest.GitPath(t) + `" "$@"
`
	if err := os.WriteFile(git, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	app := branvil.NewApp(w.Service.Config, w.URL, w.Service.Store, w.Vault, git)
	defer app.Close()
	app.SetHost(branviltest.Host{})
	path := landPath(w, 1)
	body, _ := json.Marshal(mergeInputFor(w.OK(path, w.Owner)))
	req := httptest.NewRequest("POST", w.URL+branvil.APIPrefix+path+"/merge", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+w.Owner)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, req)
	if rec.Code != 500 || !strings.Contains(log.String(), "missing object") {
		t.Errorf("%d %s %s", rec.Code, rec.Body, log.String())
	}
	wait := statusReason(t, base.WorkflowStatusFields{Reason: base.ReasonAwaitingChecks, PersonID: "rowan", RunID: "id", Head: head, WorkKind: "ticket", WorkIdentity: "ticket-url"})
	history := branvil.NewRunHistory([]branvil.RecordedRun{{URL: pull.URL, Completed: true, States: []branvil.RecordedState{{URL: pull.URL, Status: wait}}}})
	agent := app.Agent(branviltest.WS, "rowan", "Rowan", nil)
	if task, err := agent.RefreshPullRequest(t.Context(), pull.URL, history); task != nil || err != nil || !strings.Contains(log.String(), "skipping pull") || strings.Contains(log.String(), head) {
		t.Errorf("%v %v %s", task, err, log.String())
	}
}
