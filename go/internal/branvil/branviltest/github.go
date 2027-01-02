package branviltest

import (
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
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
	maintained                            []string
	tags                                  map[string]string
	releases                              []*Release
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

// Maintained are the changes of alerts, dispatches and retries received, in
// order.
func (g *GitHub) Maintained() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.maintained)
}

// maintain answers a registered command. A read has the value that Checks set
// for its endpoint.
func (g *GitHub) maintain(endpoint string, r *http.Request) (int, any) {
	if r.Method == http.MethodGet {
		if value := g.checks[endpoint]; value != nil {
			return 200, value
		}
		return 404, nil
	}
	var input map[string]string
	if r.ContentLength > 0 && json.NewDecoder(r.Body).Decode(&input) != nil {
		return 400, nil
	}
	g.maintained = append(g.maintained, strings.TrimSpace(endpoint+" "+input["ref"]+input["state"]))
	return 200, map[string]any{}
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
		if g.tags != nil {
			var scope map[string]any
			want := map[string]any{"repositories": []any{"demo"}, "permissions": map[string]any{"contents": "write"}}
			if json.NewDecoder(r.Body).Decode(&scope) != nil || !reflect.DeepEqual(scope, want) {
				g.t.Error("unexpected publication credential scope")
				write(403, nil)
				return
			}
			if status, _ := g.checks["installation_status"].(int); status != 0 {
				if status < 0 {
					panic(http.ErrAbortHandler)
				}
				write(status, nil)
				return
			}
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
	if g.tags != nil && (strings.HasPrefix(endpoint, "releases") || strings.HasPrefix(endpoint, "git/ref/tags/") || endpoint == "git/refs") {
		if repo != GitHubRepo || login != "fixture[bot]" {
			write(403, nil)
			return
		}
		g.serveRelease(w, r, endpoint, write)
		return
	}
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
			items := g.checks[r.URL.Path+"?"+r.URL.Query().Get("filter")]
			if items == nil {
				items = g.checks[key]
				if status, ok := items.(int); ok {
					write(status, nil)
					return
				}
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
	if strings.HasSuffix(r.URL.Path, "/actions/jobs/8/logs") {
		_, _ = w.Write([]byte("started\ncompleted\n"))
		return
	}
	write(g.maintain(endpoint, r))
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

// OpenPull seeds an existing pull request on the fake host.
func (g *GitHub) OpenPull(branch, login string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pulls[GitHubRepo] = append(g.pulls[GitHubRepo], map[string]any{"number": len(g.pulls[GitHubRepo]) + 1, "state": "open", "branch": branch, "user": map[string]string{"login": login}})
}

// Release holds the GitHub draft and its single manifest upload.
type Release struct {
	ID         int              `json:"id"`
	Tag        string           `json:"tag_name"`
	Body       string           `json:"body"`
	Draft      bool             `json:"draft"`
	Prerelease bool             `json:"prerelease"`
	Latest     string           `json:"make_latest"`
	Assets     []map[string]any `json:"assets"`
	Manifest   string           `json:"-"`
	SHA        string           `json:"-"`
}

func (g *GitHub) ReleaseApp(key *rsa.PublicKey) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.appKey, g.tags = key, map[string]string{}
}

func (g *GitHub) Release(tag string) Release {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, release := range g.releases {
		if release.Tag == tag {
			return *release
		}
	}
	return Release{SHA: g.tags[tag]}
}

// EditRelease changes content on the fake host between publication attempts.
func (g *GitHub) EditRelease(tag string, edit func(*Release)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, release := range g.releases {
		if release.Tag == tag {
			edit(release)
			g.tags[tag] = release.SHA
			return
		}
	}
	g.t.Fatalf("missing release %s", tag)
}

func (g *GitHub) serveRelease(w http.ResponseWriter, r *http.Request, endpoint string, write func(int, any)) {
	ref := func(sha string) {
		write(200, map[string]any{"object": map[string]string{"sha": sha, "type": "commit"}})
	}
	if tag, ok := strings.CutPrefix(endpoint, "git/ref/tags/"); ok && r.Method == "GET" {
		if sha := g.tags[tag]; sha != "" {
			ref(sha)
		} else {
			write(404, nil)
		}
		return
	}
	switch r.Method + " " + endpoint {
	case "POST git/refs":
		var in struct{ Ref, SHA string }
		if json.NewDecoder(r.Body).Decode(&in) != nil || !strings.HasPrefix(in.Ref, "refs/tags/") {
			write(400, nil)
			return
		}
		tag := strings.TrimPrefix(in.Ref, "refs/tags/")
		if g.tags[tag] != "" {
			g.t.Error("duplicate tag")
			write(422, nil)
			return
		}
		g.tags[tag] = in.SHA
		ref(in.SHA)
		return
	case "GET releases":
		write(200, g.releases)
		return
	case "POST releases":
		var item Release
		if json.NewDecoder(r.Body).Decode(&item) != nil || !item.Draft || g.tags[item.Tag] == "" || item.Prerelease != strings.HasPrefix(item.Tag, "preview/") {
			g.t.Error("invalid release draft")
			write(400, nil)
			return
		}
		for _, existing := range g.releases {
			if existing.Tag == item.Tag {
				g.t.Error("duplicate draft")
				write(422, nil)
				return
			}
		}
		item.ID, item.SHA = len(g.releases)+1, g.tags[item.Tag]
		g.releases = append(g.releases, &item)
		write(201, item)
		return
	}
	for _, item := range g.releases {
		path := "releases/" + strconv.Itoa(item.ID)
		asset := "releases/assets/" + strconv.Itoa(100+item.ID)
		switch r.Method + " " + endpoint {
		case "GET releases/tags/" + item.Tag:
			if item.Draft {
				write(404, nil)
				return
			}
			write(200, item)
		case "GET " + path:
			write(200, item)
		case "POST " + path + "/assets":
			raw, err := io.ReadAll(r.Body)
			if err != nil || !item.Draft || len(item.Assets) != 0 || r.URL.Query().Get("name") != "manifest.json" {
				g.t.Error("invalid or duplicate asset upload")
				write(422, nil)
				return
			}
			file := map[string]any{"id": 100 + item.ID, "name": "manifest.json", "state": "uploaded", "digest": fmt.Sprintf("sha256:%x", sha256.Sum256(raw))}
			item.Assets = []map[string]any{file}
			fault := g.checks["upload_failure"]
			delete(g.checks, "upload_failure")
			if fault == "starter" {
				file["state"], file["size"], file["digest"] = "starter", 0, ""
				write(502, nil)
				return
			}
			item.Manifest = string(raw)
			if fault == "lost" {
				panic(http.ErrAbortHandler)
			}
			write(201, file)
		case "DELETE " + asset:
			if !item.Draft || len(item.Assets) != 1 || item.Assets[0]["state"] != "starter" {
				g.t.Error("removed a complete asset")
				write(403, nil)
				return
			}
			item.Assets = nil
			w.WriteHeader(204)
		case "GET " + asset:
			_, _ = io.WriteString(w, item.Manifest)
			if g.checks["change_after_download"] == true {
				item.Manifest = "{}"
			}
		case "PATCH " + path:
			if !item.Draft || item.Manifest == "" || json.NewDecoder(r.Body).Decode(item) != nil || item.Draft {
				g.t.Error("invalid or duplicate publication")
				write(422, nil)
				return
			}
			write(200, item)
		default:
			continue
		}
		return
	}
	write(404, nil)
}
