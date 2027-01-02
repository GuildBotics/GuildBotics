package server

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/ops/auth"
	"guildbotics/go/internal/server/ops/commands"
	"guildbotics/go/internal/workspace"
)

func TestMain(m *testing.M) {
	basetest.Main(m, map[string]func() int{
		// Announces port 4321, then writes to stdout again.
		"announce": func() int {
			if err := AnnounceOnStdout(4321); err != nil {
				return 1
			}
			_, _ = os.Stdout.WriteString("after the notice\n")
			return 0
		},
	})
}

func options(t *testing.T) Options {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	opts := optionsForPort(t, listener.Addr().(*net.TCPAddr).Port)
	opts.listener = listener
	return opts
}

func optionsForPort(t *testing.T, port int) Options {
	// macOS reaches the temporary directory through /var, which host paths spell /private/var.
	root, err := base.NormalizePath(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	return Options{Data: filepath.Join(root, "data"), IdentityRoot: filepath.Join(root, "identity"), Port: port, Language: "en"}
}

var client = &http.Client{Transport: &http.Transport{}, Timeout: 5 * time.Second}

func call(t *testing.T, s *Server, method, path, body string) int {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, s.BaseURL()+api.Prefix+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	token, err := os.ReadFile(s.api.Auth().OwnerTokenPath())
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()
	return response.StatusCode
}

func TestTheNoticeIsTheOnlyLineStdoutCarries(t *testing.T) {
	t.Parallel()
	cmd := basetest.Command(t, "announce", basetest.NewEnv(t))
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatal(err, stderr.String())
	}
	if stdout.String() != "\n"+protocol.PortNoticePrefix+"4321\n" {
		t.Errorf("stdout %q", stdout.String())
	}
	if !strings.Contains(stderr.String(), "after the notice") {
		t.Errorf("stderr %q", stderr.String())
	}
}

func TestStartHoldsTheLockBindsThenKeepsTheOwnerTokenBeforeTheNotice(t *testing.T) {
	t.Parallel()
	opts := options(t)
	credentials := protocol.CredentialsDir(opts.Data, opts.Port)
	var announced []int
	opts.Announce = func(port int) error {
		if _, err := os.Stat(filepath.Join(credentials, protocol.OwnerTokenFile)); err != nil {
			t.Errorf("announced before the owner token: %v", err)
		}
		if running, err := protocol.Running(opts.Data, "en"); err != nil || running == nil || running.Port != opts.Port {
			t.Errorf("announced before the lock: %v, %v", running, err)
		}
		announced = append(announced, port)
		return nil
	}
	s, err := Start(opts)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(announced, []int{opts.Port}) {
		t.Errorf("announced %v", announced)
	}
	// The lock must reject a second server even with its own listener.
	second := options(t)
	second.Data, second.Announce = opts.Data, func(int) error { t.Error("a second server announced"); return nil }
	if _, err := Start(second); err == nil || err.Error() != base.T("en", "runtime.service_lock.already_running") {
		t.Errorf("a second server: %v", err)
	}
	if _, err := os.Stat(protocol.CredentialsDir(opts.Data, second.Port)); err == nil {
		t.Error("a second server wrote records")
	}
	s.Stop(false)
	held, err := s.Serve()
	if err != nil {
		t.Fatal(err)
	}
	held.Release()
}

// OPTIONS * passes the guard and gets the security headers, as every
// request does: net/http does not answer it by itself.
func TestAnAsteriskRequestPassesTheGuardLikeAnyOther(t *testing.T) {
	t.Parallel()
	// A connection queued before Start must survive until Serve. Closing
	// the listener and binding the same port again loses this connection.
	opts := options(t)
	conn, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(opts.Port))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	s, err := Start(opts)
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan struct{})
	go func() {
		defer close(served)
		if held, err := s.Serve(); err == nil {
			held.Release()
		}
	}()
	defer func() { s.Stop(true); <-served }()
	if _, err := io.WriteString(conn, "OPTIONS * HTTP/1.1\r\nHost: evil.example\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusMisdirectedRequest {
		t.Errorf("status %d", response.StatusCode)
	}
	for _, header := range []string{"X-Content-Type-Options", "Referrer-Policy", "X-Frame-Options", "Content-Security-Policy"} {
		if response.Header.Get(header) == "" {
			t.Errorf("no %s: %v", header, response.Header)
		}
	}
}

func TestAPortInUseLeavesTheRecordsAndTheLockAlone(t *testing.T) {
	t.Parallel()
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	opts := optionsForPort(t, occupied.Addr().(*net.TCPAddr).Port)
	opts.Announce = func(int) error { t.Error("announced"); return nil }
	if _, err := Start(opts); err == nil {
		t.Fatal("started on a port in use")
	}
	if _, err := os.Stat(protocol.CredentialsDir(opts.Data, opts.Port)); err == nil {
		t.Error("records were written")
	}
	if running, err := protocol.Running(opts.Data, "en"); running != nil || err != nil {
		t.Errorf("the lock is held: %v, %v", running, err)
	}
}

func TestUnreadableCredentialRecordsStopTheStartNamingTheFile(t *testing.T) {
	t.Parallel()
	// Broken JSON, a member of another version, and a token without its digest.
	for _, written := range []string{"{", `{"tokens":{},"extra":1}`, `{"tokens":{"x":{"label":"l"}}}`} {
		opts := options(t)
		opts.Language = "ja"
		path := filepath.Join(protocol.CredentialsDir(opts.Data, opts.Port), "auth.json")
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(written), 0o600); err != nil {
			t.Fatal(err)
		}
		opts.Announce = func(int) error { t.Error("announced"); return nil }
		_, err := Start(opts)
		if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "サーバーの認証の記録") {
			t.Fatalf("%s: started: %v", written, err)
		}
		if text, _ := os.ReadFile(path); string(text) != written {
			t.Errorf("%s was rewritten", written)
		}
		if _, err := os.Stat(filepath.Join(filepath.Dir(path), protocol.OwnerTokenFile)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: an owner token was written: %v", written, err)
		}
		if running, err := protocol.Running(opts.Data, "en"); running != nil || err != nil {
			t.Errorf("the lock is held: %v, %v", running, err)
		}
		// Another listener may already have reused the port.
		if err := opts.listener.Close(); !errors.Is(err, net.ErrClosed) {
			t.Errorf("closing the listener again: got %v, want net.ErrClosed", err)
		}
	}
}

func TestServerKeepsItsLockThroughDrainAndReleasesItAfterForcedWorkCancels(t *testing.T) {
	t.Parallel()
	for _, method := range []string{"api-force", "interrupt-then-cancel", "immediate-cancel"} {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			opts := options(t)
			entered, settled := make(chan struct{}), make(chan struct{})
			// The microVMs are drained once the work has ended.
			drained := make(chan bool, 1)
			opts.Commands = &commands.Runner{Drain: func(context.Context) {
				select {
				case <-settled:
					drained <- true
				default:
					drained <- false
				}
			}}
			s, err := Start(opts)
			if err != nil {
				t.Fatal(err)
			}
			if !s.api.Work.Go(func(ctx context.Context) {
				close(entered)
				<-ctx.Done()
				close(settled)
			}) {
				t.Fatal("the work refused")
			}
			memberCancelled, release := make(chan struct{}), make(chan struct{})
			finishMember := sync.OnceFunc(func() { close(release) })
			defer finishMember()
			if !s.api.MemberWork.Go(func(ctx context.Context) {
				<-ctx.Done()
				close(memberCancelled)
				<-release
			}) {
				t.Fatal("the member command was refused")
			}
			defer s.api.MemberWork.Cancel()
			type served struct {
				held *Held
				err  error
			}
			serving := make(chan served, 1)
			go func() {
				held, err := s.Serve()
				serving <- served{held, err}
			}()
			if status := call(t, s, "GET", "/health", ""); status != http.StatusOK {
				t.Fatalf("health %d", status)
			}
			<-entered
			switch method {
			case "api-force":
				if status := call(t, s, "POST", "/shutdown", `{"force":true}`); status != http.StatusAccepted {
					t.Fatalf("shutdown %d", status)
				}
			case "interrupt-then-cancel":
				s.Stop(false)
				select {
				case <-serving:
					t.Fatal("the server stopped before its work")
				case <-time.After(100 * time.Millisecond):
				}
				select {
				case <-s.api.MemberWork.Cancelled():
					t.Fatal("a stop without force cancelled the member command")
				case <-s.api.Work.Cancelled():
					t.Fatal("a stop without force cancelled the work")
				default:
				}
				if running, _ := protocol.Running(opts.Data, "en"); running == nil {
					t.Fatal("the lock was released while draining")
				}
				s.Stop(true)
			default:
				s.Stop(true)
			}
			select {
			case <-settled:
			case <-time.After(5 * time.Second):
				t.Fatal("the work was not cancelled")
			}
			select {
			case <-memberCancelled:
			case <-time.After(5 * time.Second):
				t.Fatal("the member command was not cancelled")
			}
			select {
			case <-serving:
				t.Fatal("the server stopped before the member command finished cleanup")
			case <-time.After(100 * time.Millisecond):
			}
			finishMember()
			var result served
			select {
			case result = <-serving:
			case <-time.After(5 * time.Second):
				t.Fatal("the server did not stop")
			}
			if result.err != nil {
				t.Fatal(result.err)
			}
			select {
			case after := <-drained:
				if !after {
					t.Fatal("the microVMs were drained before the work ended")
				}
			default:
				t.Fatal("the microVMs were not drained")
			}
			if running, _ := protocol.Running(opts.Data, "en"); running == nil {
				t.Fatal("the lock was released before the holder let it go")
			}
			result.held.Release()
			// A parallel test may be forking a child that briefly inherits
			// the descriptor before exec closes it.
			reopened, err := base.HoldLock(filepath.Join(opts.Data, protocol.LockFile), time.Second)
			if err != nil {
				t.Fatalf("the lock was not released: %v", err)
			}
			reopened.Release()
		})
	}
}

// embedded is a code host that records what the server asks of it.
type embedded struct {
	mu                sync.Mutex
	calls             []string
	draining, drained chan struct{}
}

func (e *embedded) record(call string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls = append(e.calls, call)
}

func (e *embedded) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusTeapot)
}
func (e *embedded) Drain(context.Context) error {
	e.record("drain")
	if e.draining != nil {
		close(e.draining)
		<-e.drained
	}
	return nil
}
func (e *embedded) CloseEvents() { e.record("close events") }
func (e *embedded) Close()       { e.record("close") }

func get(t *testing.T, s *Server, path string) int {
	t.Helper()
	response, err := client.Get(s.BaseURL() + path)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	return response.StatusCode
}

func TestEmbeddedRoutesAreUnavailableUntilPreparationFinishes(t *testing.T) {
	t.Parallel()
	for _, fails := range []bool{true, false} {
		opts := options(t)
		prepared := make(chan struct{})
		opts.WorkspaceRoot = t.TempDir()
		host := &embedded{draining: make(chan struct{}), drained: make(chan struct{})}
		opts.CodeHost = &CodeHost{Prepare: func(ctx context.Context, _ *auth.Auth, _ string, _ *MemberRuns, _ Roster) (Embedded, error) {
			<-prepared
			if fails {
				return nil, errors.New("fixture preparation failed")
			}
			return host, nil
		}}
		s, err := Start(opts)
		if err != nil {
			t.Fatal(err)
		}
		serving := make(chan error, 1)
		var held *Held
		go func() {
			var err error
			held, err = s.Serve()
			serving <- err
		}()
		for _, path := range []string{"/api/v1/session", "/git/acme/demo.git/info/refs", "/api/v1/runner/claim"} {
			if status := get(t, s, path); status != http.StatusServiceUnavailable {
				t.Errorf("%s: %d", path, status)
			}
		}
		if status := get(t, s, "/-/guildbotics/unknown"); status != http.StatusNotFound {
			t.Errorf("the reserved namespace: %d", status)
		}
		if status := call(t, s, "GET", "/health", ""); status != http.StatusOK {
			t.Errorf("health while preparing: %d", status)
		}
		if _, ok := s.api.Admit(); ok {
			t.Error("preparation must exclude every admitted operation")
		}
		close(prepared)
		if fails {
			if err := <-serving; err == nil || err.Error() != "fixture preparation failed" {
				t.Errorf("serving ended with %v", err)
			}
		} else {
			deadline := time.Now().Add(5 * time.Second)
			for get(t, s, "/git/acme/demo.git/info/refs") != http.StatusTeapot {
				if time.Now().After(deadline) {
					t.Fatal("the code host never answered")
				}
				time.Sleep(10 * time.Millisecond)
			}
			identity, err := workspace.EnsureWorkspaceIdentity(opts.IdentityRoot, s.api.Selected().Workspace, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			body, err := base.CompactJSON(protocol.MemberRequest{Version: base.BuildVersion(), WorkspaceID: identity.WorkspaceID, Arguments: []string{"help"}})
			if err != nil {
				t.Fatal(err)
			}
			s.Stop(false)
			<-host.draining
			status := call(t, s, "POST", "/member/run", body)
			close(host.drained)
			if status != http.StatusOK {
				t.Errorf("member during CI drain: %d", status)
			}
			if err := <-serving; err != nil {
				t.Error(err)
			}
			if !slices.Equal(host.calls, []string{"drain", "close events", "close"}) {
				t.Errorf("the code host was asked %v", host.calls)
			}
		}
		release, ok := s.api.Admit()
		if !ok {
			t.Error("a finished preparation must release admission")
		} else {
			release()
		}
		held.Release()
	}
}

// The workspace named, by its root or its config directory, opens and is
// remembered in the machine's registry; the one last selected opens
// otherwise.
func TestTheServerOpensTheWorkspaceNamedOrLastSelected(t *testing.T) {
	t.Parallel()
	for _, named := range []string{"root", "config", "active"} {
		opts := options(t)
		workspace := filepath.Join(t.TempDir(), "acme")
		config := filepath.Join(workspace, ".guildbotics", "config")
		if err := os.MkdirAll(config, 0o755); err != nil {
			t.Fatal(err)
		}
		switch named {
		case "root":
			opts.WorkspaceRoot = workspace
		case "config":
			opts.ConfigDir = config
		default:
			if err := os.MkdirAll(opts.Data, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(opts.Data, "active-workspace.json"), []byte(`{"workspace": "`+workspace+`"}`), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		s, err := Start(opts)
		if err != nil {
			t.Fatal(err)
		}
		want, err := base.HostDirectory(workspace, true)
		if err != nil {
			t.Fatal(err)
		}
		if got := s.api.Selected().Workspace; got != want {
			t.Errorf("%s: opened %q", named, got)
		}
		if _, err := os.Stat(filepath.Join(want, ".guildbotics", "state", "workspace.json")); err != nil {
			t.Errorf("%s: workspace identity before health check: %v", named, err)
		}
		registry, err := os.ReadFile(filepath.Join(opts.Data, "workspaces.json"))
		if quoted, _ := base.CompactJSON(want); err != nil || string(registry) != "["+quoted+"]\n" {
			t.Errorf("%s: registry %q %v", named, registry, err)
		}
		s.Stop(false)
		held, _ := s.Serve()
		held.Release()
	}
}

func TestTheRestoredWorkspaceStaysAvailableWhenRecoveryCannotWrite(t *testing.T) {
	t.Parallel()
	opts := options(t)
	opts.WorkspaceRoot = filepath.Join(filepath.Dir(opts.Data), "saved")
	opts.Commands = &commands.Runner{Home: filepath.Dir(opts.Data)}
	other := filepath.Join(filepath.Dir(opts.Data), "other")
	for _, root := range []string{opts.WorkspaceRoot, other, opts.IdentityRoot} {
		if err := os.MkdirAll(root, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	held, err := base.AcquireIdentityLock(opts.IdentityRoot, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if held != nil {
			held.Release()
		}
	}()
	s, err := Start(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		s.Stop(false)
		if held, err := s.Serve(); err != nil {
			t.Error(err)
		} else {
			held.Release()
		}
	}()
	handler := s.api.Handler()
	token, err := os.ReadFile(s.api.Auth().OwnerTokenPath())
	if err != nil {
		t.Fatal(err)
	}
	callAPI := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), method, s.BaseURL()+api.Prefix+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	if got := callAPI("GET", "/config/status", ""); got.Code != http.StatusOK || !strings.Contains(got.Body.String(), opts.WorkspaceRoot) {
		t.Fatalf("recovery screen: %d %s", got.Code, got.Body)
	}
	body, err := base.CompactJSON(map[string]any{"workspace_dir": other})
	if err != nil {
		t.Fatal(err)
	}
	if got := callAPI("POST", "/workspace", body); got.Code < 500 || s.api.Selected().Workspace != opts.WorkspaceRoot {
		t.Fatalf("switch under lock: %d %s; selected %q", got.Code, got.Body, s.api.Selected().Workspace)
	}
	held.Release()
	held = nil
	if got := callAPI("POST", "/workspace", body); got.Code != http.StatusOK || s.api.Selected().Workspace != other {
		t.Fatalf("switch after release: %d %s; selected %q", got.Code, got.Body, s.api.Selected().Workspace)
	}
	if saved, err := workspace.ReadActive(opts.Data); err != nil || saved != other {
		t.Fatalf("saved workspace %q: %v", saved, err)
	}
}
