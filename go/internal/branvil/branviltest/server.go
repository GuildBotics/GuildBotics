// Package branviltest runs the code host in process for the tests that
// drive it over HTTP: its server on a loopback port, a seeded world, Git
// without the machine's configuration, and the records of a stopped
// server's database.
package branviltest

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/store"
)

// OwnerToken is the host owner's Bearer token the test host accepts.
const OwnerToken = "test-owner-token"

// SessionCookie and SessionCSRF are the browser session the test host
// accepts.
const (
	SessionCookie = "test_session=fixture"
	SessionCSRF   = "test-csrf"
)

// Host authenticates the owner as the GuildBotics server does, by a token
// and a browser session of its own.
type Host struct{}

// CheckSession accepts SessionCookie, with SessionCSRF on a write.
func (Host) CheckSession(cookie string, csrf *string) (string, error) {
	if !slices.ContainsFunc(strings.Split(cookie, ";"), func(p string) bool { return strings.TrimSpace(p) == SessionCookie }) {
		return "", branvil.ErrUnauthorized
	}
	if csrf != nil && *csrf != SessionCSRF {
		return "", branvil.ErrCSRFMismatch
	}
	return SessionCSRF, nil
}

// OwnerToken is whether token is OwnerToken.
func (Host) OwnerToken(token string) bool { return token == OwnerToken }

// RunnerClient echoes what reached the host, so tests see the delegation.
func (Host) RunnerClient(w http.ResponseWriter, _ *http.Request, target string, binary bool) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"target": target, "binary": binary})
}

// Initialize creates the data directory dataDir with owner as its owner, as
// the server's first start does with its own name, and an empty
// configuration for the tests to extend.
func Initialize(t testing.TB, dataDir, owner string) {
	t.Helper()
	layout := branvil.Layout(dataDir)
	if err := layout.Create(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(layout.ConfigFile(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(layout.DB(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Write(func(w *store.Writer) error {
		_, err := branvil.InsertMember(w, branvil.NewMember{Name: owner, Kind: branvil.MemberOwner})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// Server is the service on a data directory, served on a loopback port.
type Server struct {
	t testing.TB
	// URL is the base URL, and Data the data directory.
	URL, Data string
	// Vault outlives the server, as a host's vault does.
	Vault   branvil.Vault
	Service *branvil.Service
	http    *httptest.Server
	// client reaches http over a transport of its own: a connection of a
	// test in a synctest bubble never sits in http.DefaultTransport, which
	// every other server's Close closes from outside the bubble.
	client *http.Client
}

// GitPath is the git the service and the tests run.
func GitPath(t testing.TB) string {
	t.Helper()
	path, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	path, err = filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

// Start serves the service on dataDir with vault on a new loopback port.
func Start(t testing.TB, dataDir string, vault branvil.Vault) *Server {
	t.Helper()
	return StartAs(t, dataDir, vault, "")
}

// StartAs is Start with the service's permanent base URL baseURL (the
// listener's when empty), as a service restored on another machine keeps
// its address: its links name it, and so do its Git hooks, so a push then
// does not reach this server.
func StartAs(t testing.TB, dataDir string, vault branvil.Vault, baseURL string) *Server {
	t.Helper()
	return listen(t, dataDir, vault, baseURL, Host{})
}

// StartHosted is Start with host as the service's host, as the Hub
// embeds it with its own.
func StartHosted(t testing.TB, dataDir string, vault branvil.Vault, host branvil.Host) *Server {
	t.Helper()
	return listen(t, dataDir, vault, "", host)
}

func listen(t testing.TB, dataDir string, vault branvil.Vault, baseURL string, host branvil.Host) *Server {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if baseURL == "" {
		baseURL = "http://" + listener.Addr().String()
	}
	return start(t, dataDir, vault, baseURL, host, func(h http.Handler) *httptest.Server {
		s := &httptest.Server{Listener: listener, Config: &http.Server{Handler: h}}
		s.Start()
		return s
	})
}

// start opens the service on dataDir and serves its handler with serve.
func start(t testing.TB, dataDir string, vault branvil.Vault, baseURL string, host branvil.Host, serve func(http.Handler) *httptest.Server) *Server {
	t.Helper()
	cfg, err := branvil.LoadConfig("", dataDir)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := branvil.Open(t.Context(), cfg, vault, baseURL, GitPath(t))
	if err != nil {
		t.Fatal(err)
	}
	svc.SetHost(host)
	server := serve(svc.HandlerWith(svc.TestRoutes()))
	s := &Server{t: t, URL: server.URL, Data: dataDir, Vault: vault, Service: svc, http: server, client: server.Client()}
	t.Cleanup(s.Stop)
	return s
}

// Transport reaches the server, also when it serves in memory.
func (s *Server) Transport() http.RoundTripper { return s.client.Transport }

// Stop drains the requests in flight and closes the service; stopping
// again does nothing.
func (s *Server) Stop() {
	if s.http == nil {
		return
	}
	s.http.CloseClientConnections()
	s.Service.Events.Close()
	s.http.Close()
	if err := s.Service.Close(); err != nil {
		s.t.Error(err)
	}
	s.http = nil
}

// Call sends method to the API path (relative to /api/v1) with token as
// its Bearer token and body as JSON (none when nil). It returns the status
// and the JSON response, or its text when it is not JSON.
func (s *Server) Call(method, path, token string, body any) (int, any) {
	s.t.Helper()
	var payload io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			s.t.Fatal(err)
		}
		payload = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, s.URL+branvil.APIPrefix+path, payload)
	if err != nil {
		s.t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return s.Do(req)
}

// Do sends req and returns the status and the JSON response, or its text.
func (s *Server) Do(req *http.Request) (int, any) {
	s.t.Helper()
	resp, err := s.client.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer resp.Body.Close()
	text, _ := io.ReadAll(resp.Body)
	var v any
	if json.Unmarshal(text, &v) != nil {
		v = string(text)
	}
	return resp.StatusCode, v
}

// Get, Post, Put, Patch and Delete are Call with their method.
func (s *Server) Get(path, token string) (int, any) { return s.Call("GET", path, token, nil) }
func (s *Server) Post(path, token string, body any) (int, any) {
	return s.Call("POST", path, token, body)
}
func (s *Server) Put(path, token string, body any) (int, any) {
	return s.Call("PUT", path, token, body)
}
func (s *Server) Patch(path, token string, body any) (int, any) {
	return s.Call("PATCH", path, token, body)
}
func (s *Server) Delete(path, token string) (int, any) { return s.Call("DELETE", path, token, nil) }

// OK is Get that requires 200 and returns the body.
func (s *Server) OK(path, token string) J {
	s.t.Helper()
	status, v := s.Get(path, token)
	if status != http.StatusOK {
		s.t.Fatalf("GET %s: %d %v", path, status, v)
	}
	return J{v}
}

// Want is Call that requires status and returns the body.
func (s *Server) Want(status int, method, path, token string, body any) J {
	s.t.Helper()
	got, v := s.Call(method, path, token, body)
	if got != status {
		s.t.Fatalf("%s %s: %d %v, not %d", method, path, got, v, status)
	}
	return J{v}
}

// Member creates a member of kind (`agent` or `runner`) as owner and
// returns a token of it.
func (s *Server) Member(owner, name, kind string) string {
	s.t.Helper()
	s.Want(http.StatusCreated, "POST", "/members", owner, map[string]any{"name": name, "kind": kind})
	if kind == "runner" {
		return s.FixtureToken(name, "runner")
	}
	return s.Want(http.StatusCreated, "POST", "/members/"+name+"/tokens", owner, map[string]any{"label": "test"}).S("token")
}

// WantError requires the response to be an API error of status and code.
func WantError(t testing.TB, status int, body any, wantStatus int, wantCode, what string) {
	t.Helper()
	if status != wantStatus || (J{body}).At("error").S("code") != wantCode {
		t.Errorf("%s: %d %v, not %d %s", what, status, body, wantStatus, wantCode)
	}
}

// Encode is a repository path as one path segment.
func Encode(path string) string { return strings.ReplaceAll(path, "/", "%2F") }

// Git re-executes the test executable when it invokes a service hook.
func init() {
	if code, ok := branvil.RunUpstreamAskpass(os.Args[1:], os.Getenv, os.Stdout); ok {
		os.Exit(code)
	}
	if len(os.Args) == 4 && os.Args[1] == "server" && os.Args[2] == "git-hook" && !strings.HasPrefix(os.Args[3], "-") {
		withoutExitSleep()
		os.Exit(branvil.RunHook(os.Args[3], os.Getenv, os.Stdin, os.Stderr))
	}
}
func (Host) MachineAllowed(string, bool) bool  { return false }
func (Host) MachineRunners() map[string]string { return nil }
