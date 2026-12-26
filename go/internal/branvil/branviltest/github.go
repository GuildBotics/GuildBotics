package branviltest

import (
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/runner"
)

const GitHubRepo = "octo/demo"

type GitHub struct {
	t                                     testing.TB
	server                                *httptest.Server
	dir                                   string
	backend                               *cgi.Handler
	mu                                    sync.Mutex
	tokens                                map[string]string
	appKey                                *rsa.PublicKey
	issued                                int
	expireSoon                            bool
	reads, unchanged, gitReads, gitWrites int
	pulls                                 map[string][]map[string]any
	checks                                map[string]any
	loseAnswer                            bool
	refuseCreate                          bool
	creates                               int
	createReached, createRelease          chan struct{}
	changes                               int
	alertChanges                          []string
	dispatches                            []string
}

func NewGitHub(t testing.TB) *GitHub {
	t.Helper()
	dir := t.TempDir()
	config := filepath.Join(dir, "gitconfig")
	if err := os.WriteFile(config, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	g := &GitHub{t: t, dir: dir, tokens: map[string]string{}, checks: map[string]any{}, pulls: make(map[string][]map[string]any)}
	g.backend = &cgi.Handler{Path: GitPath(t), Args: []string{"http-backend"}, Root: "/git", Dir: dir,
		Env: runner.GitEnv(config, []string{"GIT_PROJECT_ROOT=" + dir, "GIT_HTTP_EXPORT_ALL=1"})}
	g.server = httptest.NewServer(http.HandlerFunc(g.serve))
	t.Cleanup(g.server.Close)
	return g
}

func (g *GitHub) Configure(data string) {
	config := fmt.Sprintf("[upstream]\npoll_idle_secs=3600\npoll_active_secs=3600\n[upstream.github]\napi_url=%q\nweb_url='https://github.test'\ngit_url=%q\n", g.server.URL, g.server.URL+"/git")
	if err := os.WriteFile(branvil.Layout(data).ConfigFile(), []byte(config), 0o600); err != nil {
		g.t.Fatal(err)
	}
}

func (g *GitHub) Seed(w *World) {
	g.SeedRepository(w, GitHubRepo)
}

func (g *GitHub) SeedRepository(w *World, repo string) {
	dir := filepath.Join(g.dir, repo+".git")
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		g.t.Fatal(err)
	}
	g.Git("clone", "--bare", w.Work, dir)
	g.Git("--git-dir", dir, "config", "http.receivepack", "true")
}

func (g *GitHub) Git(args ...string) string {
	g.t.Helper()
	out, err := Git(g.t, g.dir, args...)
	if err != nil {
		g.t.Fatalf("fake GitHub git failed: %s: %v", out, err)
	}
	return out
}

func (g *GitHub) RepoGit(args ...string) string {
	g.t.Helper()
	return g.Git(append([]string{"--git-dir", filepath.Join(g.dir, GitHubRepo+".git")}, args...)...)
}

func (g *GitHub) Commit(branch, message string, parent bool) string {
	g.t.Helper()
	tree := g.RepoGit("rev-parse", "refs/heads/"+branch+"^{tree}")
	args := []string{"commit-tree", tree, "-m", message}
	if parent {
		args = append(args, "-p", "refs/heads/"+branch)
	}
	sha := g.RepoGit(args...)
	g.RepoGit("update-ref", "refs/heads/"+branch, sha)
	return sha
}

func (g *GitHub) Account(token, login string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.tokens[token] = login
}

func (g *GitHub) App(key *rsa.PublicKey, expireSoon bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.appKey, g.expireSoon = key, expireSoon
}

func (g *GitHub) Counters() (int, int, int, int, int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.reads, g.unchanged, g.gitReads, g.gitWrites, g.issued
}

func (g *GitHub) RefuseCreation(refuse bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.refuseCreate = refuse
}

func (g *GitHub) Creates() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.creates
}

func (g *GitHub) LoseCreateAnswer() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.loseAnswer = true
}

// PauseCreate delays the reply after GitHub has created the pull request.
func (g *GitHub) PauseCreate() (reached <-chan struct{}, release func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.createReached, g.createRelease = make(chan struct{}), make(chan struct{})
	return g.createReached, sync.OnceFunc(func() { close(g.createRelease) })
}

func (g *GitHub) SetPull(key string, value any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pulls[GitHubRepo][0][key] = value
}

func (g *GitHub) Pull() J {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.pulls[GitHubRepo]) == 0 {
		return J{}
	}
	data, _ := json.Marshal(g.pulls[GitHubRepo][0])
	var v any
	_ = json.Unmarshal(data, &v)
	return J{v}
}

func (g *GitHub) Checks(endpoint string, value any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.checks[endpoint] = value
}

// AlertChanges are the changes of alerts received, and Dispatches the
// workflows and retries asked for, in order.
func (g *GitHub) AlertChanges() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.alertChanges)
}

func (g *GitHub) Dispatches() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.dispatches)
}

// SetAlert changes an alert as a person on GitHub does.
func (g *GitHub) SetAlert(number int, state, by, comment string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.setAlert(strconv.Itoa(number), state, by, "false positive", comment)
}

func (g *GitHub) setAlert(id, state, by, reason, comment string) map[string]any {
	alert := maps.Clone(g.checks["alert/"+id].(map[string]any))
	g.changes++
	at := time.Date(2026, 1, 1, 0, 0, g.changes, 0, time.UTC).Format(time.RFC3339)
	alert["state"], alert["updated_at"] = state, at
	alert["dismissed_by"], alert["dismissed_at"], alert["dismissed_reason"], alert["dismissed_comment"] = nil, nil, nil, nil
	if state == "dismissed" {
		alert["dismissed_by"], alert["dismissed_at"] = map[string]string{"login": by}, at
		alert["dismissed_reason"], alert["dismissed_comment"] = reason, comment
	}
	g.checks["alert/"+id] = alert
	return alert
}

// changeCodeScanning answers the changes of alerts and the dispatches. The
// value alert_patch refuses a change with that status; lost_alert applies it
// and loses the answer; after_alert are values that take effect with it.
func (g *GitHub) changeCodeScanning(endpoint, login string, r *http.Request) (int, any) {
	if name, ok := strings.CutPrefix(endpoint, "actions/workflows/"); ok {
		var input struct {
			Ref    string
			Inputs map[string]string
		}
		if json.NewDecoder(r.Body).Decode(&input) != nil {
			return 400, nil
		}
		g.dispatches = append(g.dispatches, fmt.Sprintf("%s %s %s", name, input.Ref, input.Inputs["max_paths"]))
		return 204, nil
	}
	if name, ok := strings.CutPrefix(endpoint, "actions/"); ok {
		g.dispatches = append(g.dispatches, name)
		return 201, map[string]any{}
	}
	id, ok := strings.CutPrefix(endpoint, "code-scanning/alerts/")
	var input map[string]string
	if !ok || g.checks["alert/"+id] == nil || json.NewDecoder(r.Body).Decode(&input) != nil {
		return 404, nil
	}
	g.alertChanges = append(g.alertChanges, id+" "+input["state"])
	if status, refused := g.checks["alert_patch"].(int); refused {
		return status, map[string]string{"message": "alert change refused"}
	}
	alert := g.setAlert(id, input["state"], login, input["dismissed_reason"], input["dismissed_comment"])
	if after, ok := g.checks["after_alert"].(map[string]any); ok {
		delete(g.checks, "after_alert")
		maps.Copy(g.checks, after)
	}
	if g.checks["lost_alert"] != nil {
		delete(g.checks, "lost_alert")
		return 502, nil
	}
	return 200, alert
}

func (g *GitHub) verifyJWT(jwt string) bool {
	fields := strings.Split(jwt, ".")
	if g.appKey == nil || len(fields) != 3 {
		return false
	}
	claims, e := base64.RawURLEncoding.DecodeString(fields[1])
	sig, err := base64.RawURLEncoding.DecodeString(fields[2])
	if e != nil || err != nil {
		return false
	}
	digest := sha256.Sum256([]byte(fields[0] + "." + fields[1]))
	if rsa.VerifyPKCS1v15(g.appKey, crypto.SHA256, digest[:], sig) != nil {
		return false
	}
	var identity struct{ Iss, Iat, Exp int64 }
	if json.Unmarshal(claims, &identity) != nil {
		return false
	}
	now := time.Now().Unix()
	return identity.Iss == 42 && identity.Iat <= now && now < identity.Exp && identity.Exp-identity.Iat == 600
}

func (g *GitHub) serve(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/git/") {
		user, token, ok := r.BasicAuth()
		push := strings.HasSuffix(r.URL.Path, "git-receive-pack") || r.URL.Query().Get("service") == "git-receive-pack"
		g.mu.Lock()
		login := g.tokens[token]
		allowed := ok && user == "x-access-token" && login != "" && (!push || login == "mira-bot" || login == "fixture[bot]")
		if allowed {
			if push {
				g.gitWrites++
			} else {
				g.gitReads++
			}
		}
		g.mu.Unlock()
		if !allowed {
			w.Header().Set("WWW-Authenticate", "Basic realm=github-test")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		g.backend.ServeHTTP(w, r)
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.reads++
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	login := g.tokens[token]
	write := func(status int, v any) {
		body, _ := json.Marshal(v)
		if r.Method == http.MethodGet && status == 200 {
			etag := fmt.Sprintf("%q", sha256.Sum256(body))
			w.Header().Set("ETag", etag)
			if r.Header.Get("If-None-Match") == etag {
				g.unchanged++
				w.WriteHeader(http.StatusNotModified)
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}
	if r.URL.Path == "/app" || r.URL.Path == "/app/installations/7/access_tokens" {
		if !g.verifyJWT(token) {
			write(401, map[string]string{"message": "invalid JWT"})
			return
		}
		if r.URL.Path == "/app" {
			write(200, map[string]string{"slug": "fixture"})
			return
		}
		g.issued++
		name := fmt.Sprintf("fixture-installation-%d", g.issued)
		g.tokens[name] = "fixture[bot]"
		expires := time.Now().Add(time.Hour)
		if g.expireSoon {
			expires = time.Now().Add(30 * time.Second)
		}
		write(201, map[string]any{"token": name, "expires_at": expires.UTC().Format(time.RFC3339)})
		return
	}
	if login == "" {
		write(401, map[string]string{"message": "invalid account"})
		return
	}
	if r.URL.Path == "/user" {
		write(200, map[string]string{"login": login})
		return
	}
	parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/repos/"), "/", 3)
	if len(parts) != 3 {
		write(404, nil)
		return
	}
	repo, endpoint := strings.Join(parts[:2], "/"), parts[2]
	if endpoint == "pulls" {
		if r.Method == http.MethodGet {
			_, head, _ := strings.Cut(r.URL.Query().Get("head"), ":")
			found := []map[string]any{}
			for _, pull := range g.pulls[repo] {
				if pull["state"] == "open" && pull["branch"] == head {
					g.readPullHead(repo, pull)
					found = append(found, pull)
				}
			}
			write(200, found)
			return
		}
		g.creates++
		if g.refuseCreate {
			write(503, map[string]string{"message": "creation refused"})
			return
		}
		var input map[string]string
		if json.NewDecoder(r.Body).Decode(&input) != nil {
			write(400, nil)
			return
		}
		for _, pull := range g.pulls[repo] {
			if pull["state"] == "open" && pull["branch"] == input["head"] {
				write(422, map[string]string{"message": "existing pull request"})
				return
			}
		}
		n := len(g.pulls[repo]) + 1
		pull := map[string]any{"number": n, "state": "open", "draft": false, "mergeable": true, "mergeable_state": "clean",
			"user": map[string]string{"login": login}, "html_url": fmt.Sprintf("https://github.test/%s/pull/%d", repo, n),
			"branch": input["head"], "title": input["title"], "body": input["body"]}
		if state, ok := g.checks["mergeable_state"]; ok {
			pull["mergeable_state"] = state
		}
		g.pulls[repo] = append(g.pulls[repo], pull)
		g.readPullHead(repo, pull)
		if g.createReached != nil {
			close(g.createReached)
			<-g.createRelease
			g.createReached = nil
		}
		if g.loseAnswer {
			g.loseAnswer = false
			write(503, map[string]string{"message": "reply lost"})
			return
		}
		write(201, pull)
		return
	}
	if raw, ok := strings.CutPrefix(endpoint, "pulls/"); ok {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > len(g.pulls[repo]) {
			write(404, nil)
			return
		}
		pull := g.pulls[repo][n-1]
		if status, ok := g.checks["pull_read_status"].(int); ok && r.Method == http.MethodGet {
			write(status, map[string]string{"message": "pull read refused"})
			return
		}
		if r.Method == http.MethodPatch {
			var input map[string]string
			if json.NewDecoder(r.Body).Decode(&input) != nil {
				write(400, nil)
				return
			}
			for key, val := range input {
				pull[key] = val
			}
		}
		g.readPullHead(repo, pull)
		write(200, pull)
		return
	}
	if branch, ok := strings.CutPrefix(endpoint, "git/ref/heads/"); ok {
		sha, err := Git(g.t, g.dir, "--git-dir", filepath.Join(g.dir, repo+".git"), "rev-parse", "--verify", "refs/heads/"+branch)
		if err != nil {
			write(404, nil)
			return
		}
		write(200, map[string]any{"object": map[string]string{"sha": sha}})
		return
	}
	for _, key := range []string{"workflow_runs", "check_suites", "check_runs"} {
		endpoint := strings.ReplaceAll(key, "_", "-")
		if key == "workflow_runs" {
			endpoint = "actions/runs"
		}
		if strings.HasSuffix(r.URL.Path, "/"+endpoint) {
			if state := g.checks["mergeable_state_after_checks"]; state != nil {
				g.pulls[repo][0]["mergeable_state"] = state
			}
			items := g.checks[r.URL.Path+"?"+r.URL.Query().Get("filter")]
			if items == nil {
				items = g.checks[key]
			}
			if items == nil {
				items = []any{}
			}
			write(200, map[string]any{"total_count": 0, key: items})
			return
		}
	}
	if strings.Contains(r.URL.Path, "/dependabot/alerts") {
		if v, ok := g.checks[r.URL.Path+"?"+r.URL.RawQuery]; ok {
			if page, ok := v.(struct {
				Body any
				Link string
			}); ok {
				w.Header().Set("Link", page.Link)
				v = page.Body
			}
			write(200, v)
			return
		}
		write(403, map[string]string{"message": "alerts disabled"})
		return
	}
	if r.Method != http.MethodGet {
		write(g.changeCodeScanning(endpoint, login, r))
		return
	}
	if key, value, ok := g.codeScanning(endpoint, r); ok {
		if status, refused := g.checks[key+"_status"].(int); refused {
			write(status, map[string]string{"message": key + " refused"})
			return
		}
		write(200, value)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/actions/jobs/8/logs") {
		_, _ = w.Write([]byte("started\ncompleted\n"))
		return
	}
	write(404, nil)
}

// codeScanning answers the reads of branch rules, alerts and analyses. The
// value under the returned key is set with Checks, and key_status refuses it.
func (g *GitHub) codeScanning(endpoint string, r *http.Request) (string, any, bool) {
	list := func(key string) (string, any, bool) {
		if items := g.checks[key]; items != nil {
			return key, items, true
		}
		return key, []any{}, true
	}
	id, analysis := strings.CutPrefix(endpoint, "code-scanning/analyses/")
	alert, single := strings.CutPrefix(endpoint, "code-scanning/alerts/")
	merge, merged := strings.CutPrefix(endpoint, "git/commits/merge-")
	switch {
	case merged:
		// The test merge of a pull request into the current default branch,
		// unless merge_base names an earlier commit of it.
		n, _ := strconv.Atoi(merge)
		pull := g.pulls[GitHubRepo][n-1]
		g.readPullHead(GitHubRepo, pull)
		base, _ := Git(g.t, g.dir, "--git-dir", filepath.Join(g.dir, GitHubRepo+".git"), "rev-parse", "refs/heads/main")
		if earlier, ok := g.checks["merge_base"].(string); ok {
			base = earlier
		}
		return "commit", map[string]any{"parents": []any{map[string]any{"sha": base}, pull["head"]}}, true
	case single && strings.HasSuffix(alert, "/instances"):
		return list("instances")
	case single && g.checks["alert/"+alert] != nil:
		return "alert", g.checks["alert/"+alert], true
	case strings.HasPrefix(endpoint, "rules/branches/"):
		return list("branch_rules")
	case strings.HasPrefix(endpoint, "branches/"):
		if branch := g.checks["branch_protection"]; branch != nil {
			return "branch", branch, true
		}
		contexts := g.checks["protected_contexts"]
		if contexts == nil {
			contexts = []string{}
		}
		return "branch", map[string]any{"protected": true, "protection": map[string]any{"required_status_checks": map[string]any{"contexts": contexts}}}, true
	case endpoint == "git/commits/merge":
		// The analyzed test merge is of the current head unless merged_head
		// names another.
		head := g.checks["merged_head"]
		if head == nil {
			g.readPullHead(GitHubRepo, g.pulls[GitHubRepo][0])
			head = g.pulls[GitHubRepo][0]["head"].(map[string]string)["sha"]
		}
		return "commit", map[string]any{"parents": []any{map[string]any{"sha": "base"}, map[string]any{"sha": head}}}, true
	case endpoint == "code-scanning/alerts" && r.URL.Query().Get("pr") != "":
		return list("pull_alerts")
	case endpoint == "code-scanning/alerts" && r.URL.Query().Get("state") != "open":
		return list("base_alerts_" + r.URL.Query().Get("state"))
	case endpoint == "code-scanning/alerts":
		return list("base_alerts")
	case strings.HasPrefix(endpoint, "actions/workflows/"):
		_, items, _ := list("daily_runs")
		return "daily_runs", map[string]any{"workflow_runs": items}, true
	case strings.HasPrefix(endpoint, "actions/runs/"):
		_, items, _ := list("daily_jobs")
		return "daily_jobs", map[string]any{"jobs": items}, true
	case endpoint == "code-scanning/analyses" && g.checks["analyses/"+r.URL.Query().Get("ref")] != nil:
		return list("analyses/" + r.URL.Query().Get("ref"))
	case endpoint == "code-scanning/analyses":
		return list("analyses")
	case analysis && r.Header.Get("Accept") == "application/sarif+json":
		return "sarif", g.checks["sarif/"+id], true
	}
	return "", nil, false
}

func (g *GitHub) readPullHead(repo string, pull map[string]any) {
	if pull["state"] == "closed" && pull["merged"] == true {
		return
	}
	if sha, ok := pull["reported_sha"].(string); ok && sha != "" {
		pull["head"] = map[string]string{"sha": sha}
		return
	}
	branch, _ := pull["branch"].(string)
	sha, err := Git(g.t, g.dir, "--git-dir", filepath.Join(g.dir, repo+".git"), "rev-parse", "--verify", "refs/heads/"+branch)
	if err == nil {
		pull["head"] = map[string]string{"sha": sha}
	}
}
