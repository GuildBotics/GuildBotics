package api_test

import (
	"crypto/sha256"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/loopbackauth"
	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/ops/commands"
	"guildbotics/go/internal/server/servertest"
)

var variable = regexp.MustCompile(`\{[^}]+\}`)

// concrete is a path of the route's pattern.
func concrete(path string) string {
	return strings.TrimSuffix(variable.ReplaceAllString(path, "missing"), "missing$")
}

func owned(auth loopbackauth.RouteAuth) bool {
	return auth == loopbackauth.OwnerSession || auth == loopbackauth.OwnerOrConsent
}

// sessionOf opens a browser session through the entry link the owner asks
// for: its Cookie header and its CSRF value. The cookie is this server's,
// out of reach of page scripts and of other sites.
func sessionOf(t *testing.T, f *servertest.Fixture) (cookie, csrf string) {
	t.Helper()
	link := f.Call(t, "POST", api.Prefix+"/session/links", nil)
	if link.Status != http.StatusCreated {
		t.Fatalf("link: %d %s", link.Status, link.Body)
	}
	_, code, _ := strings.Cut(link.JSON(t)["url"].(string), "#")
	started := f.Do(t, f.Request(t, "POST", api.Prefix+"/session", map[string]any{"code": code}))
	if started.Status != http.StatusOK {
		t.Fatalf("session: %d %s", started.Status, started.Body)
	}
	cookie, attributes, _ := strings.Cut(started.Header.Get("Set-Cookie"), ";")
	set := strings.Split(strings.ReplaceAll(attributes, " ", ""), ";")
	if !strings.HasPrefix(cookie, f.Auth.CookieName()+"=") || !slices.Contains(set, "HttpOnly") ||
		!slices.Contains(set, "SameSite=Strict") || !slices.Contains(set, "Path=/") {
		name, _, _ := strings.Cut(cookie, "=")
		t.Fatalf("session cookie %q with %q", name, attributes)
	}
	return cookie, started.JSON(t)["csrf"].(string)
}

func TestEveryOwnerRouteRefusesMissingAndUnknownCredentialsBeforeRunning(t *testing.T) {
	t.Parallel()
	f := servertest.New(t, servertest.Options{NoWorkspace: true})
	routes, _ := f.API.Routes()
	for _, route := range routes {
		if !owned(route.Auth) {
			continue
		}
		for _, credentials := range [][]string{nil, {"Authorization", "Bearer gbt_0123456789abcdef_wrong"}} {
			response := f.Do(t, f.Request(t, route.Method, api.Prefix+concrete(route.Path), nil, credentials...))
			if response.Status != http.StatusUnauthorized {
				t.Errorf("%s %s: %d", route.Method, route.Path, response.Status)
			}
			if response.Header.Get("X-Content-Type-Options") != "nosniff" {
				t.Errorf("%s %s: %v", route.Method, route.Path, response.Header)
			}
			for name := range response.Header {
				if strings.HasPrefix(strings.ToLower(name), "access-control-") {
					t.Errorf("%s %s: %s", route.Method, route.Path, name)
				}
			}
			want := `{"code":"unauthorized","context":{},"message":"` + base.T("en", "app_api.errors.unauthorized") + `"}`
			if string(response.Body) != want {
				t.Errorf("%s %s: %s", route.Method, route.Path, response.Body)
			}
		}
	}
	if f.API.Shutdown.Stopping() {
		t.Error("an unauthenticated request asked for the stop")
	}
}

func TestNextIsAPathOfThisServer(t *testing.T) {
	t.Parallel()
	for _, ok := range []string{"/", "/commands?x=1", "/a/b"} {
		if !api.SameOriginPath(ok) {
			t.Errorf("%q", ok)
		}
	}
	for _, bad := range []string{"", "commands", "//evil.example", `/\evil.example`, "/a b", "/a#b", "/" + strings.Repeat("a", 2048)} {
		if api.SameOriginPath(bad) {
			t.Errorf("%q", bad)
		}
	}
	// Through the entry: a link lands only on a path of this server.
	f := servertest.New(t, servertest.Options{NoWorkspace: true})
	if response := f.Call(t, "POST", api.Prefix+"/session/links", map[string]any{"next": "//evil.example"}); response.Status != http.StatusUnprocessableEntity {
		t.Errorf("a link to another host: %d", response.Status)
	}
	// Absent is the root; null names no path.
	if response := f.Call(t, "POST", api.Prefix+"/session/links", map[string]any{"next": nil}); response.Status != http.StatusUnprocessableEntity || response.JSON(t)["code"] != "validation_error" {
		t.Errorf("a null next: %d %s", response.Status, response.Body)
	}
	if response := f.Call(t, "POST", api.Prefix+"/session/links", map[string]any{}); response.Status != http.StatusCreated || !strings.HasPrefix(response.JSON(t)["url"].(string), servertest.Origin+"/enter#") {
		t.Errorf("no next: %d %s", response.Status, response.Body)
	}
	response := f.Call(t, "POST", api.Prefix+"/session/links", map[string]any{"next": "/commands?x=1"})
	if url := response.JSON(t)["url"].(string); !strings.HasPrefix(url, servertest.Origin+"/enter?next=%2Fcommands%3Fx%3D1#") {
		t.Errorf("link %s", url)
	}
}

func TestOldRoutesAreAbsentAndRootIsUnderTheGuard(t *testing.T) {
	t.Parallel()
	f := servertest.New(t, servertest.Options{NoWorkspace: true})
	paths := []string{"/index.html", "/-/enter", "/-/authorize", "/assets/app.js"}
	routes, _ := f.API.Routes()
	for _, route := range routes {
		paths = append(paths, "/api"+concrete(route.Path))
	}
	for _, path := range paths {
		if response := f.Do(t, f.Request(t, "GET", path, nil)); response.Status != http.StatusNotFound {
			t.Errorf("%s: %d", path, response.Status)
		}
	}
	for host, status := range map[string]int{"127.0.0.1:8765": http.StatusServiceUnavailable, "evil.example": http.StatusMisdirectedRequest} {
		request := f.Request(t, "GET", "/", nil)
		request.Host = host
		response := f.Do(t, request)
		if response.Status != status || response.Header.Get("Content-Security-Policy") == "" {
			t.Errorf("%s: %d %v", host, response.Status, response.Header)
		}
	}
}

// A path of GuildBotics' own spelled with escapes is no route of it, as
// an undecoded router reads it; the code host reads its own paths.
func TestEscapedPathsNameNoRouteOfGuildBotics(t *testing.T) {
	t.Parallel()
	f := servertest.New(t, servertest.Options{NoWorkspace: true, CodeHost: true})
	var reached []string
	f.API.AttachCodeHost(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = append(reached, r.URL.EscapedPath())
		w.WriteHeader(http.StatusAccepted)
	}))
	for path, status := range map[string]int{
		api.Prefix + "/health": http.StatusOK, api.Prefix + "/%68ealth": http.StatusNotFound,
		"/commands": http.StatusServiceUnavailable, "/%63ommands": http.StatusNotFound,
		"/repos/%61.git/info/refs": http.StatusAccepted,
	} {
		response := f.Call(t, "GET", path, nil)
		if response.Status != status || response.Header.Get("Content-Security-Policy") == "" {
			t.Errorf("%s: %d", path, response.Status)
		}
	}
	if !slices.Equal(reached, []string{"/repos/%61.git/info/refs"}) {
		t.Errorf("the code host read %v", reached)
	}
}

// Every route is registered through loopbackauth.Handle, which refuses an
// unclassified one; the code host's slot classifies its own.
func TestRoutersRegisterRoutesOnlyThroughTheClassifiedCatalogs(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob(filepath.Join(must(filepath.Abs(".")), "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	direct := regexp.MustCompile(`\.(Handle|HandleFunc)\(`)
	count := 0
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range direct.FindAllIndex(source, -1) {
			receiver := string(source[:match[0]])
			if !strings.HasSuffix(receiver, "loopbackauth") && !(filepath.Base(file) == "diagnostic_logging.go" && strings.HasSuffix(receiver, "l.output")) {
				count++
			}
		}
	}
	if count != 1 {
		t.Errorf("%d direct registrations: register the route in the classified catalog", count)
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func TestErrorSentencesFollowRequestLanguageAndExplicitReasonsPassThrough(t *testing.T) {
	t.Parallel()
	for _, language := range []string{"en", "ja"} {
		for _, reason := range []string{"", "Already translated"} {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest("GET", "/", nil)
			request.Header.Set("x-guildbotics-language", language)
			api.Refuse(recorder, request, &commands.Refusal{Status: http.StatusBadRequest, Code: "invalid_ticket_timeline_range", Reason: reason})
			want := reason
			if want == "" {
				want = base.T(language, "app_api.errors.invalid_ticket_timeline_range")
			}
			var body map[string]any
			if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || recorder.Code != http.StatusBadRequest || body["message"] != want {
				t.Errorf("%s %q: %d %s", language, reason, recorder.Code, recorder.Body)
			}
		}
	}
	if base.T("ja", "app_api.errors.invalid_ticket_timeline_range") == base.T("en", "app_api.errors.invalid_ticket_timeline_range") {
		t.Error("the sentences do not differ")
	}
	// Through a route, the language of the request.
	f := servertest.New(t, servertest.Options{NoWorkspace: true})
	for _, language := range []string{"en", "ja", ""} {
		response := f.Do(t, f.Request(t, "POST", api.Prefix+"/shutdown", nil, "x-guildbotics-language", language))
		if response.JSON(t)["message"] != base.T(base.Language(language), "app_api.errors.unauthorized") {
			t.Errorf("%q: %s", language, response.Body)
		}
	}
}

// records/golden/api-routes.json: every frozen route is registered, and the
// registered routes are frozen ones but for those added since.
func TestRegisteredRoutesAreFrozenEndpoints(t *testing.T) {
	t.Parallel()
	text, err := os.ReadFile(filepath.Join(must(filepath.Abs(".")), "..", "..", "..", "..", "records", "golden", "api-routes.json"))
	if err != nil {
		t.Fatal(err)
	}
	var frozen [][2]string
	if err := json.Unmarshal(text, &frozen); err != nil {
		t.Fatal(err)
	}
	f := servertest.New(t, servertest.Options{NoWorkspace: true})
	routes, _ := f.API.Routes()
	for _, route := range routes {
		// These endpoints were added after the golden was captured.
		if strings.HasPrefix(route.Path, "/hub-status") || route.Path == "/ticket-timeline" ||
			route.Path == "/diagnostics/traces/{id}/files" || route.Path == "/diagnostics/traces/{id}/file" {
			continue
		}
		if route.Method == "GET" && (route.Path == "/member/redaction-keys" || route.Path == "/service/member-ticket-load" || route.Path == "/commands/runs/{id}" ||
			route.Path == "/clients/{target}" || route.Path == "/clients/{target}/binary") ||
			route.Method == "POST" && (route.Path == "/git-credentials" || route.Path == "/commands/runs/{id}/cancel" || strings.HasPrefix(route.Path, "/config/providers/")) {
			continue
		}
		found := slices.ContainsFunc(frozen, func(e [2]string) bool {
			return strings.ToUpper(e[0]) == route.Method && variable.ReplaceAllString(e[1], "{}") == variable.ReplaceAllString(route.Path, "{}")
		})
		if !found {
			t.Errorf("%s %s is not a frozen endpoint", route.Method, route.Path)
		}
	}
	// And every frozen endpoint is registered.
	for _, e := range frozen {
		if !slices.ContainsFunc(routes, func(route loopbackauth.Route) bool {
			return strings.ToUpper(e[0]) == route.Method && variable.ReplaceAllString(e[1], "{}") == variable.ReplaceAllString(route.Path, "{}")
		}) {
			t.Errorf("missing %s %s", e[0], e[1])
		}
	}
}

// Every route registered so far that changes something starts nothing a
// stop waits for, and says what it writes instead.
func TestStoppingServerRefusesTheRoutesThatStartWork(t *testing.T) {
	t.Parallel()
	f := servertest.New(t, servertest.Options{NoWorkspace: true})
	f.Keys.Set(servertest.Locked)
	check := func(method, path string, status int, code string) {
		t.Helper()
		result := f.Call(t, method, api.Prefix+path, "not json")
		if result.Status != status {
			t.Fatalf("%s %s: %d %s", method, path, result.Status, result.Body)
		}
		if method != "HEAD" && result.JSON(t)["code"] != code {
			t.Fatalf("%s %s: %s", method, path, result.Body)
		}
	}
	check("POST", "/commands/run", 422, "validation_error")
	f.Call(t, "POST", api.Prefix+"/shutdown", map[string]any{})
	routes, stopping := f.API.Routes()
	for i, route := range routes {
		if stopping[i] {
			check(route.Method, concrete(route.Path), http.StatusServiceUnavailable, "server_stopping")
		}
	}
	check("HEAD", "/intelligences/cli-agents/codex/usage", 503, "server_stopping")
	check("POST", "/member/plan", 422, "member_invalid_request")
	check("POST", "/commands/runs/codex/cancel", 404, "command_run_not_active")
}

func TestEveryMutatingRouteIsClassifiedForAStoppingServer(t *testing.T) {
	t.Parallel()
	allowed := map[string]string{
		"POST /hub-status":            "updates the device-local maintenance phase",
		"POST /hub-status/confirm":    "writes a device-local confirmation for the displayed update",
		"POST /system-alerts/dismiss": "dismisses a device-local alert",
		"PUT /runtime/debug":          "writes device-local debug settings",
		"POST /scheduler/stop":        "asks for the service to stop",
		"POST /shutdown":              "asks for the stop itself",
		"POST /apps/authorizations":   "a consent code held in memory",
		"POST /apps/token":            "a machine-local app token digest",
		"POST /session":               "machine-local authentication records",
		"POST /session/links":         "an entry code held in memory",
		"POST /member/run":            "member work stays available during graceful drain until Work closes",
		"POST /member/git":            "a transfer stays available during graceful drain until Work closes",
		"POST /member/plan":           "validates and describes arguments without writing",
		"POST /git-credentials":       "rotates a code host token without writing shared configuration",
		"POST /local-api/proof":       "computes a proof without writing",

		"DELETE /device/workspaces": "updates the device-local workspace registry",

		"PATCH /service/settings":                          "writes device-local service settings",
		"POST /config/providers/branvil/workspaces":        "lists code host workspaces",
		"POST /config/providers/branvil/workspaces/create": "creates a code host namespace",
		"POST /config/providers/branvil/git_config":        "returns Git configuration",
		"POST /config/providers/slack/app-registrations":   "builds a manifest link",
		"POST /config/providers/slack/verify-tokens":       "checks Slack setup",

		"POST /commands/runs/{id}/cancel":                       "cancels a run the server holds already, starting none",
		"POST /commands/input-files":                            "keeps an upload synchronously, starting no work",
		"POST /intelligences/decisions/credential":              "writes the workspace secret synchronously",
		"POST /intelligences/agent-environment/ci-images":       "loads an image archive into Branvil's runner, without config writes",
		"POST /intelligences/agent-environment/ci-images/state": "reads Branvil's CI settings",
	}
	for route := range sharedConfigRequests(t, "unused") {
		allowed[route] = "writes shared configuration synchronously"
	}
	f := servertest.New(t, servertest.Options{NoWorkspace: true})
	routes, stopping := f.API.Routes()
	seen := map[string]bool{}
	for i, route := range routes {
		key := route.Method + " " + route.Path
		if route.Method != "GET" && !stopping[i] {
			if allowed[key] == "" {
				t.Errorf("%s: refuse it while stopping, or say why not", key)
			}
			seen[key] = true
		}
	}
	for key := range allowed {
		if !seen[key] {
			t.Errorf("%s is no longer a mutating route that a stopping server answers", key)
		}
	}
}

func TestClassifiedRoutesAreUnderTheGuardAndTheReservedNamespace(t *testing.T) {
	t.Parallel()
	ui := t.TempDir()
	f := servertest.New(t, servertest.Options{NoWorkspace: true, UI: ui, CodeHost: true, HookPaths: []string{"/-/hooks/pre-receive"}})
	f.API.AttachCodeHost(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }))
	cookie, _ := sessionOf(t, f)
	routes, _ := f.API.Routes()
	var paths [][2]string
	for _, route := range routes {
		paths = append(paths, [2]string{api.Prefix + concrete(route.Path), route.Method})
	}
	for _, path := range api.MainPaths {
		paths = append(paths, [2]string{concrete(path), "GET"})
	}
	paths = append(paths, [2]string{"/assets/app.js", "GET"}, [2]string{"/-/guildbotics/other", ""}, [2]string{"/anything/of/the/code/host", ""})
	// The embedded code host's own routes, the runner's member runs and
	// client release among them, are behind the same guard and outside
	// GuildBotics' namespace.
	code := branviltest.Start(t, filepath.Join(t.TempDir(), "branvil"), &branvil.MemoryVault{})
	inventory := code.Service.RouteInventory()
	for _, route := range inventory {
		if strings.HasPrefix(route.Path, "/-/guildbotics") {
			t.Errorf("Branvil owns %s", route.Path)
		}
		paths = append(paths, [2]string{concrete(route.Path), route.Method})
	}
	for _, path := range []string{"/api/v1/runner/member-runs/package", "/api/v1/runner/member-runs/{id}/stream", "/api/v1/runner/clients/{target}"} {
		if !slices.ContainsFunc(inventory, func(route loopbackauth.Route) bool { return route.Path == path }) {
			t.Errorf("the code host has no %s", path)
		}
	}
	seen := map[[2]string]bool{}
	for _, pair := range paths {
		if seen[pair] {
			t.Errorf("duplicate %v", pair)
		}
		seen[pair] = true
		path, method := pair[0], pair[1]
		methods := []string{method}
		if method == "GET" {
			methods = append(methods, "HEAD")
		} else if method == "" {
			methods = []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"}
		}
		for _, method := range methods {
			for _, c := range []struct {
				host, origin string
				status       int
			}{
				{"evil.invalid", servertest.Origin, http.StatusMisdirectedRequest},
				{"127.0.0.1:8765", "http://evil.invalid", http.StatusForbidden},
			} {
				request := f.Request(t, method, path, nil, "Origin", c.origin)
				request.Host = c.host
				if response := f.Do(t, request); response.Status != c.status {
					t.Errorf("%s %s from %s: %d", method, path, c.host, response.Status)
				}
			}
		}
	}
	// A hook of the code host carries its own secret.
	request := f.Request(t, "POST", "/-/hooks/pre-receive", nil)
	request.Host = "evil.invalid"
	if response := f.Do(t, request); response.Status != http.StatusTeapot {
		t.Errorf("a hook: %d", response.Status)
	}
	for _, route := range routes {
		if !owned(route.Auth) || route.Method == "GET" {
			continue
		}
		response := f.Do(t, f.Request(t, route.Method, api.Prefix+concrete(route.Path), nil, "Cookie", cookie))
		if response.Status != http.StatusForbidden || response.JSON(t)["code"] != "csrf_mismatch" {
			t.Errorf("%s %s without CSRF: %d %s", route.Method, route.Path, response.Status, response.Body)
		}
	}
	// Not even the code host answers in GuildBotics' namespace.
	for _, path := range []string{"/-/guildbotics/repos", "/-/guildbotics/api/other", "/-/guildbotics/api//health"} {
		if response := f.Do(t, f.Request(t, "GET", path, nil)); response.Status != http.StatusNotFound || len(response.Body) != 0 {
			t.Errorf("%s: %d %s", path, response.Status, response.Body)
		}
	}
	if response := f.Call(t, "DELETE", api.Prefix+"/health", nil); response.Status != http.StatusNotFound {
		t.Errorf("another method: %d", response.Status)
	}
}

func TestTheCodeHostAnswersOnceAttached(t *testing.T) {
	t.Parallel()
	f := servertest.New(t, servertest.Options{NoWorkspace: true, CodeHost: true, HookPaths: []string{"/-/hooks/post-receive"}})
	for _, path := range []string{"/repos/a.git/info/refs", "/-/hooks/post-receive"} {
		if response := f.Do(t, f.Request(t, "GET", path, nil)); response.Status != http.StatusServiceUnavailable || len(response.Body) != 0 {
			t.Errorf("%s before: %d", path, response.Status)
		}
	}
	// Meanwhile the API answers.
	if response := f.Call(t, "GET", api.Prefix+"/health", nil); response.Status != http.StatusOK {
		t.Errorf("health: %d", response.Status)
	}
	f.API.AttachCodeHost(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	}))
	for _, path := range []string{"/repos/a.git/info/refs", "/-/hooks/post-receive"} {
		if response := f.Do(t, f.Request(t, "GET", path, nil)); response.Status != http.StatusAccepted || response.Header.Get("Content-Security-Policy") == "" {
			t.Errorf("%s after: %d", path, response.Status)
		}
	}
	// Without a code host, the hooks are under the guard and nothing else
	// answers.
	plain := servertest.New(t, servertest.Options{NoWorkspace: true, HookPaths: []string{"/-/hooks/post-receive"}})
	request := plain.Request(t, "POST", "/-/hooks/post-receive", nil)
	request.Host = "evil.invalid"
	if response := plain.Do(t, request); response.Status != http.StatusMisdirectedRequest {
		t.Errorf("a hook without a code host: %d", response.Status)
	}
	if response := plain.Do(t, plain.Request(t, "GET", "/repos/a.git/info/refs", nil)); response.Status != http.StatusNotFound {
		t.Errorf("no code host: %d", response.Status)
	}
}

func TestHealthNamesTheServerItsWorkspaceAndThisMachine(t *testing.T) {
	t.Parallel()
	f := servertest.New(t, servertest.Options{})
	first := f.Call(t, "GET", api.Prefix+"/health", nil)
	if first.Status != http.StatusOK {
		t.Fatalf("%d %s", first.Status, first.Body)
	}
	body := first.JSON(t)
	if body["status"] != "ok" || body["version"] != base.BuildVersion() || body["service_instance_id"] != "instance" ||
		body["workspace"] != f.Workspace() || body["machine_name"] != servertest.MachineName {
		t.Errorf("health %s", first.Body)
	}
	identity, err := os.ReadFile(filepath.Join(f.Workspace(), ".guildbotics", "state", "workspace.json"))
	if err != nil || !strings.Contains(string(identity), body["workspace_id"].(string)) {
		t.Errorf("workspace identity %s: %v", identity, err)
	}
	if _, err := os.Stat(filepath.Join(f.Data(), "device.json")); err != nil {
		t.Error(err)
	}
	second := f.Call(t, "GET", api.Prefix+"/health", nil).JSON(t)
	if second["workspace_id"] != body["workspace_id"] || second["command_time"].(float64) <= body["command_time"].(float64) {
		t.Errorf("again %v", second)
	}
	none := servertest.New(t, servertest.Options{NoWorkspace: true}).Call(t, "GET", api.Prefix+"/health", nil).JSON(t)
	if none["workspace"] != nil || none["workspace_id"] != nil {
		t.Errorf("no workspace %v", none)
	}
	// An identity in another shape is not read as one.
	if err := os.WriteFile(filepath.Join(f.Data(), "device.json"), []byte(`{"device_id":"x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if response := f.Call(t, "GET", api.Prefix+"/health", nil); response.Status != http.StatusInternalServerError {
		t.Errorf("a damaged identity: %d", response.Status)
	}
}

func TestShutdownAsksTheServerToStop(t *testing.T) {
	t.Parallel()
	// An unknown member, an unknown reason, no JSON, and more than the
	// body limit.
	for _, body := range []string{`{"force":false,"extra":1}`, `{"reason":"other"}`, `[`, `{"force":true}` + strings.Repeat(" ", 2<<20)} {
		f := servertest.New(t, servertest.Options{NoWorkspace: true})
		response := f.Call(t, "POST", api.Prefix+"/shutdown", body)
		if response.Status != http.StatusUnprocessableEntity || response.JSON(t)["code"] != "validation_error" {
			t.Errorf("%.20s: %d %s", body, response.Status, response.Body)
		}
		if f.API.Shutdown.Stopping() {
			t.Errorf("%.20s asked for the stop", body)
		}
	}
	for force, body := range map[bool]string{false: "", true: `{"force":true,"interrupt":true,"reason":"update"}`} {
		f := servertest.New(t, servertest.Options{NoWorkspace: true})
		response := f.Call(t, "POST", api.Prefix+"/shutdown", body)
		if response.Status != http.StatusAccepted || string(response.Body) != `{"service_running":false}` {
			t.Errorf("%q: %d %s", body, response.Status, response.Body)
		}
		select {
		case <-f.API.Shutdown.Stopped():
		default:
			t.Errorf("%q did not ask for the stop", body)
		}
		select {
		case <-f.API.Shutdown.Cancelled():
			if !force {
				t.Error("a stop without force cancels the work")
			}
		default:
			if force {
				t.Error("a forced stop does not cancel the work")
			}
		}
	}
}

// A client proves the port's holder is its server before it sends the
// token; an entry link opens a browser session; an app gets a token through
// the owner's consent, which reaches only the routes consent may.
func TestAnOwnerLetsABrowserAndAnAppIn(t *testing.T) {
	t.Parallel()
	f := servertest.New(t, servertest.Options{NoWorkspace: true})
	id, _, _ := strings.Cut(strings.TrimPrefix(f.Token, "gbt_"), "_")
	nonce := strings.Repeat("ab", 32)
	proof := f.Do(t, f.Request(t, "POST", api.Prefix+"/local-api/proof", map[string]any{"token_id": id, "nonce": nonce}))
	if want, _ := f.Auth.Proof(id, nonce); proof.Status != http.StatusOK || proof.JSON(t)["proof"] != want {
		t.Errorf("proof %d %s", proof.Status, proof.Body)
	}
	for _, request := range []map[string]any{{"token_id": "0123456789abcdef", "nonce": nonce}, {"token_id": id, "nonce": "short"}} {
		if response := f.Do(t, f.Request(t, "POST", api.Prefix+"/local-api/proof", request)); response.Status == http.StatusOK {
			t.Errorf("proof for %v", request)
		}
	}
	cookie, csrf := sessionOf(t, f)
	if response := f.Do(t, f.Request(t, "GET", api.Prefix+"/session", nil, "Cookie", cookie)); response.JSON(t)["csrf"] != csrf {
		t.Errorf("session %s", response.Body)
	}
	if response := f.Do(t, f.Request(t, "GET", api.Prefix+"/session", nil, "Authorization", "Bearer "+f.Token)); response.Status != http.StatusUnauthorized {
		t.Errorf("a token is no session: %d", response.Status)
	}
	if response := f.Do(t, f.Request(t, "POST", api.Prefix+"/session", map[string]any{"code": "spent"})); response.Status != http.StatusUnauthorized {
		t.Errorf("an unknown code: %d", response.Status)
	}
	verifier := strings.Repeat("v", 43)
	sum := sha256.Sum256([]byte(verifier))
	const redirect = "http://127.0.0.1:54321/callback"
	consent := map[string]any{"client": "Laptop", "redirect_uri": redirect, "state": "s", "code_challenge": loopbackauth.B64(sum[:])}
	authorized := f.Do(t, f.Request(t, "POST", api.Prefix+"/apps/authorizations", consent, "Cookie", cookie, loopbackauth.CSRFHeader, csrf))
	if authorized.Status != http.StatusCreated {
		t.Fatalf("consent %d %s", authorized.Status, authorized.Body)
	}
	to := must(base.ParseURL(authorized.JSON(t)["redirect"].(string)))
	code := ""
	for _, pair := range to.QueryPairs() {
		if pair[0] == "code" {
			code = pair[1]
		}
	}
	exchange := map[string]any{"code": code, "redirect_uri": redirect, "code_verifier": verifier}
	issued := f.Do(t, f.Request(t, "POST", api.Prefix+"/apps/token", exchange))
	if issued.Status != http.StatusCreated || issued.JSON(t)["label"] != "app:Laptop" {
		t.Fatalf("token %d %s", issued.Status, issued.Body)
	}
	if again := f.Do(t, f.Request(t, "POST", api.Prefix+"/apps/token", exchange)); again.Status != http.StatusBadRequest || again.JSON(t)["code"] != "invalid" {
		t.Errorf("a spent code: %d %s", again.Status, again.Body)
	}
	app := "Bearer " + issued.JSON(t)["token"].(string)
	routes, _ := f.API.Routes()
	for _, route := range routes {
		if !owned(route.Auth) {
			continue
		}
		response := f.Do(t, f.Request(t, route.Method, api.Prefix+concrete(route.Path), nil, "Authorization", app))
		if (response.Status == http.StatusUnauthorized) != (route.Auth == loopbackauth.OwnerSession) {
			t.Errorf("an app on %s %s: %d", route.Method, route.Path, response.Status)
		}
	}
	if response := f.Call(t, "POST", api.Prefix+"/apps/authorizations", map[string]any{"client": "Laptop", "redirect_uri": "https://example.com/", "state": "s", "code_challenge": loopbackauth.B64(sum[:])}); response.Status != http.StatusBadRequest {
		t.Errorf("a remote redirect: %d", response.Status)
	}
	// An app runs nothing in a directory of this machine.
	run := map[string]any{"command": "functions/get_os_ui_language", "cwd": "/"}
	if response := f.Do(t, f.Request(t, "POST", api.Prefix+"/commands/run", run, "Authorization", app)); response.Status != http.StatusBadRequest || response.JSON(t)["code"] != "command_client_cwd_refused" {
		t.Errorf("an app's run: %d %s", response.Status, response.Body)
	}
}

// A CLI's consent reaches only the routes a CLI runs commands, member work,
// Git credentials, its client and entry links through; every other owner
// route refuses it. Its redaction keys are the identity's and the
// workspace's secret names.
func TestConsentIsConfinedToCLIRoutesAndEntryLinks(t *testing.T) {
	t.Parallel()
	f := servertest.New(t, servertest.Options{})
	for _, dir := range []string{filepath.Join(f.Root, "identity"), f.Workspace()} {
		config := filepath.Join(dir, ".guildbotics", "config")
		if err := os.MkdirAll(config, 0o755); err != nil {
			t.Fatal(err)
		}
		keys := "keys: [CUSTOM_CREDENTIAL]\n"
		if dir == f.Workspace() {
			keys = "keys: [WORKSPACE_CREDENTIAL, CUSTOM_CREDENTIAL]\n"
		}
		if err := os.WriteFile(filepath.Join(config, "secrets.yml"), []byte(keys), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	permitted := []string{
		"GET /health", "GET /clients/{target}", "GET /clients/{target}/binary", "POST /commands/run",
		"GET /commands/runs/{id}", "POST /commands/runs/{id}/cancel", "GET /member/redaction-keys",
		"POST /member/run", "POST /member/plan", "POST /member/git", "POST /git-credentials", "POST /session/links",
	}
	consent := "Bearer " + f.AppToken(t, "Laptop")
	routes, _ := f.API.Routes()
	for _, route := range routes {
		key := route.Method + " " + route.Path
		allowed := slices.Contains(permitted, key)
		if (route.Auth == loopbackauth.OwnerOrConsent) != allowed {
			t.Errorf("%s: %v", key, route.Auth)
		}
		if !owned(route.Auth) {
			continue
		}
		response := f.Do(t, f.Request(t, route.Method, api.Prefix+concrete(route.Path), nil, "Authorization", consent))
		if (response.Status == http.StatusUnauthorized) == allowed {
			t.Errorf("a consent on %s: %d", key, response.Status)
		}
		if key == "GET /member/redaction-keys" {
			var keys []string
			if err := json.Unmarshal(response.Body, &keys); err != nil || !slices.Equal(keys, []string{"CUSTOM_CREDENTIAL", "WORKSPACE_CREDENTIAL"}) {
				t.Errorf("redaction keys %s", response.Body)
			}
		}
	}
}
