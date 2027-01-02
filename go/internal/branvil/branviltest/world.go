package branviltest

import (
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/loopbackauth"
	"guildbotics/go/internal/runner"
)

// WS and Repo are the world's workspace and repository.
const (
	WS   = "acme"
	Repo = "acme/demo"
)

// World is a seeded service: the workspace acme with acme/demo, which has an
// initial main and the labels bug, feature, docs and ui, and needs no
// approval for a merge, and the members alice (the owner) and the agents
// rowan and mira.
type World struct {
	T   testing.TB
	Dir string
	*Server
	// Owner, Rowan and Mira are the tokens of the members.
	Owner, Rowan, Mira string
	// Work is the local repository used for pushes over Smart HTTP.
	Work string
}

// NewWorld seeds a world; configure edits the initialized data directory
// before the service reads it.
func NewWorld(t testing.TB, configure func(data string)) *World {
	t.Helper()
	dir := t.TempDir()
	data := filepath.Join(dir, "data")
	Initialize(t, data, "alice")
	if configure != nil {
		configure(data)
	}
	s := Start(t, data, &branvil.MemoryVault{})
	w := &World{T: t, Dir: dir, Server: s, Owner: OwnerToken}
	s.Want(http.StatusCreated, "POST", "/workspaces", w.Owner, map[string]any{"name": WS})
	s.Want(http.StatusCreated, "POST", "/repos", w.Owner,
		map[string]any{"path": Repo, "default_branch": "main", "labels": []string{"bug", "feature", "docs", "ui"}})
	s.Want(http.StatusOK, "PATCH", w.RepoPath(), w.Owner, map[string]any{"revision": 1, "required_approvals": 0})
	w.Rowan = s.Member(w.Owner, "rowan", "agent")
	w.Mira = s.Member(w.Owner, "mira", "agent")
	w.Work = filepath.Join(dir, "work")
	if err := os.MkdirAll(w.Work, 0o700); err != nil {
		t.Fatal(err)
	}
	w.Git("init", "-q", "-b", "main")
	w.write("README.md", "demo\n")
	w.Git("add", "README.md")
	w.Git("commit", "-qm", "initial")
	w.PushTo(Repo, "main")
	return w
}

// RepoPath is the API path of the world's repository.
func (w *World) RepoPath() string { return "/repos/" + Encode(Repo) }

// PushTo updates the given repository over HTTP as the owner.
func (w *World) PushTo(repo, refspec string) {
	w.T.Helper()
	w.ownerGit("push", "-q", w.URL+"/git/"+repo+".git", refspec)
}

// FixtureToken seeds internal credentials without exposing a public issuance route.
func (s *Server) FixtureToken(name, scope string) string {
	s.t.Helper()
	id := strings.ReplaceAll(loopbackauth.RandomSecret(16), "_", "-")
	secret := loopbackauth.RandomSecret(32)
	if err := s.Service.FixtureToken(name, scope, id, secret); err != nil {
		s.t.Fatal(err)
	}
	return "bvt_" + scope + "-" + id + "_" + secret
}

// ownerGit runs git over HTTP in the work clone as the owner, with a token
// of its own.
func (w *World) ownerGit(args ...string) {
	w.T.Helper()
	token := w.FixtureToken("alice", "push")
	defer w.Want(204, "DELETE", "/members/alice/tokens/tok_"+strings.Split(token, "_")[1], w.Owner, nil)
	if out, err := GitHTTP(w.T, w.Work, "alice", token, args...); err != nil {
		w.T.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func (w *World) write(file, content string) {
	path := filepath.Join(w.Work, file)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		w.T.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		w.T.Fatal(err)
	}
}

// Git runs git in the work clone without the machine's configuration and
// returns its trimmed output.
func (w *World) Git(args ...string) string {
	w.T.Helper()
	out, err := Git(w.T, w.Work, args...)
	if err != nil {
		w.T.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

// Git runs git in dir without the machine's configuration (an empty global
// configuration, a fixed identity) and returns its trimmed output.
func Git(t testing.TB, dir string, args ...string) (string, error) {
	t.Helper()
	return git(t, dir, nil, args...)
}

// GitHTTP authenticates a Git request without putting credentials in its arguments.
func GitHTTP(t testing.TB, dir, member, token string, args ...string) (string, error) {
	t.Helper()
	header := "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(member+":"+token))
	return git(t, dir, []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.extraHeader", "GIT_CONFIG_VALUE_0=" + header}, args...)
}

func git(t testing.TB, dir string, env []string, args ...string) (string, error) {
	t.Helper()
	global := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(global, []byte("[user]\n\tname = Test\n\temail = test@example.invalid\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(GitPath(t), args...)
	cmd.Dir = dir
	cmd.Env = runner.GitEnv(global, env)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// PushChange commits a file change on branch (created from the current HEAD
// when missing) and pushes it to the bare repository. Returns the new tip.
func (w *World) PushChange(branch, file, content string) string {
	w.T.Helper()
	if _, err := Git(w.T, w.Work, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch); err == nil {
		w.Git("checkout", "-q", branch)
	} else {
		w.Git("checkout", "-q", "-b", branch)
	}
	w.write(file, content)
	w.Git("add", file)
	w.Git("commit", "-qm", "change "+file)
	w.PushTo(Repo, "+HEAD:refs/heads/"+branch)
	return w.Git("rev-parse", "HEAD")
}

// Restart stops the service and starts it again on its data directory and
// vault, on a new port.
func (w *World) Restart() {
	w.T.Helper()
	w.Server.Stop()
	w.Server = Start(w.T, w.Data, w.Vault)
}

// OnTestClock stops w and runs f with w served again in a synctest bubble,
// whose clock advances only while the service and f both wait, however slow
// the machine is. The server is in memory, out of reach of the hooks of a
// push: push before.
func (w *World) OnTestClock(t *testing.T, f func(t *testing.T, w *World)) {
	t.Helper()
	w.Stop()
	// The bubble's clock starts in 2000, before the records of w.
	stopped := time.Now().Round(0)
	synctest.Test(t, func(t *testing.T) {
		time.Sleep(time.Until(stopped))
		inside := *w
		inside.T = t
		inside.Server = start(t, w.Data, w.Vault, w.URL, Host{}, func(h http.Handler) *httptest.Server { return httptest.NewTestServer(t, h) })
		f(t, &inside)
	})
}

// Ticket creates a ticket titled title as mira.
func (w *World) Ticket(title string) J {
	w.T.Helper()
	return w.Want(http.StatusCreated, "POST", w.RepoPath()+"/tickets", w.Mira, map[string]any{"title": title, "body": "b"})
}

// OpenPull opens a pull request of head as mira, linking tickets.
func (w *World) OpenPull(head string, tickets any) J {
	w.T.Helper()
	return w.Want(http.StatusCreated, "POST", w.RepoPath()+"/pulls", w.Mira, map[string]any{
		"head": head, "title": "PR " + head, "body": "body", "tickets": tickets,
		"public_text": map[string]any{"title": "PR " + head, "body": "body"},
	}).At("pull")
}

// SeedRepair seeds the first ticket with the repair records left by CI.
func (w *World) SeedRepair(assignee string) J {
	t := w.T
	t.Helper()
	repair := w.Want(201, "POST", w.RepoPath()+"/tickets", w.Owner,
		map[string]any{"title": "Repair main", "assignee": assignee, "lane": "new"})
	head := w.Git("rev-parse", "main")
	w.Stop()
	EditRecords(t, branvil.Layout(w.Data).DB(), store.Tickets, func(v map[string]any) {
		v["repair"] = map[string]any{"jobs": []any{"test"}, "reported": head}
	})
	if err := branvil.Reindex(w.Data, io.Discard); err != nil {
		t.Fatal(err)
	}
	w.Restart()
	return w.OK(w.RepoPath()+"/tickets/"+repair.S("key"), w.Owner)
}
