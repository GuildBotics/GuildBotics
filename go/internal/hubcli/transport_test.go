package hubcli

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/v2"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/ops/auth"
	"guildbotics/go/internal/server/servertest"
)

const (
	peerToken     = "gbt_0123456789abcdef_fixture-token"
	peerWorkspace = "019691c2-8dc0-7654-8000-000000000042"
)

type cliPeer struct {
	env     basetest.Env
	data    string
	release func()
}

func writeFixture(t *testing.T, path, text string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
}

func newCLIPeer(t *testing.T, handler http.HandlerFunc) cliPeer {
	t.Helper()
	env := cliTestEnv(t)
	home, err := base.Canonicalize(env.Home)
	if err != nil {
		t.Fatal(err)
	}
	env.Home = home
	env = env.With("HOME", home)
	root := filepath.Join(env.Home, "machine")
	data := filepath.Join(root, "data")
	workspace := filepath.Join(env.Home, "workspace")
	writeFixture(t, filepath.Join(workspace, ".guildbotics/state/workspace.json"),
		`{"schema_version":4,"workspace_id":"`+peerWorkspace+`","created_at":"2026-11-06T00:00:00Z"}`, 0o600)
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const prefix = "/-/guildbotics/api"
		route := strings.TrimPrefix(r.URL.Path, prefix)
		r.URL.Path = route
		w.Header().Set("Content-Type", "application/json")
		if route == "/local-api/proof" {
			var body struct {
				ID    string `json:"token_id"`
				Nonce string `json:"nonce"`
			}
			if err := json.UnmarshalRead(r.Body, &body); err != nil || body.ID != "0123456789abcdef" || r.Header.Get("Authorization") != "" {
				t.Errorf("invalid proof request")
				http.Error(w, "refused", 400)
				return
			}
			hash := sha256.Sum256([]byte("fixture-token"))
			answer := protocol.Proof(hex.EncodeToString(hash[:]), body.ID, body.Nonce)
			fmt.Fprintf(w, `{"proof":%q}`, answer)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+peerToken {
			t.Errorf("missing authenticated proof for %s", route)
			http.Error(w, "refused", http.StatusUnauthorized)
			return
		}
		handler(w, r)
	}))
	t.Cleanup(peer.Close)
	_, portText, _ := strings.Cut(peer.URL, "127.0.0.1:")
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	held, err := protocol.HoldLock(data, port, "en")
	if err != nil {
		t.Fatal(err)
	}
	release := sync.OnceFunc(held.Release)
	t.Cleanup(release)
	writeFixture(t, filepath.Join(protocol.CredentialsDir(data, port), protocol.OwnerTokenFile), peerToken, 0o600)
	return cliPeer{env: env.With("GUILDBOTICS_HOME", root, "GUILDBOTICS_WORKSPACE_ROOT", workspace,
		"GUILDBOTICS_SERVER_PORT", portText, "LANGUAGE", "en"), data: data, release: release}
}

func TestCLIRunSendsArgumentsAndStdinOnceWithoutSendingTheWorkingDirectory(t *testing.T) {
	t.Parallel()
	for _, lostResponse := range []bool{false, true} {
		t.Run(fmt.Sprintf("lost-response=%t", lostResponse), func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var paths []string
			var call int
			var id string
			var working string
			const message = "日本語\nreview"
			p := newCLIPeer(t, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				paths = append(paths, r.Method+" "+r.URL.Path)
				switch r.URL.Path {
				case "/health":
					fmt.Fprintf(w, `{"workspace_id":%q,"service_instance_id":"fixture","command_time":100000}`, peerWorkspace)
				case "/commands/run":
					call++
					var request protocol.RunRequest
					if err := json.UnmarshalRead(r.Body, &request, json.RejectUnknownMembers(true)); err != nil {
						t.Errorf("invalid run: %v", err)
					}
					if request.Command != "ask" || request.Person == nil || *request.Person != "alice" ||
						request.Message != message ||
						request.ExpectedWorkspace == nil || *request.ExpectedWorkspace != peerWorkspace ||
						!slices.Equal(request.Args, []string{"topic=review", "value"}) {
						t.Errorf("wrong run request: %+v", request)
					}
					if request.Preflight || request.RequestID == nil || call != 1 {
						t.Errorf("invalid submission %d: %+v", call, request)
						http.Error(w, "invalid", 400)
						return
					}
					id = *request.RequestID
					if !strings.HasPrefix(id, "fixture.100000.") {
						t.Errorf("receipt omitted: %q", id)
					}
					if lostResponse {
						conn, _, err := w.(http.Hijacker).Hijack()
						if err == nil {
							_ = conn.Close()
						}
						return
					}
					io.WriteString(w, `{"state":"running"}`)
				default:
					if r.URL.Path != "/commands/runs/"+id {
						t.Errorf("unexpected command request %s", r.URL.Path)
					}
					io.WriteString(w, "{\"state\":\"finished\",\"status\":200,\"result\":{\"output\":\"review output\"}}")
				}
			})
			mu.Lock()
			caller := filepath.Join(p.env.Home, "caller")
			working = filepath.Join(caller, "work")
			mu.Unlock()
			writeFixture(t, filepath.Join(working, "input.txt"), "original", 0o600)
			writeFixture(t, filepath.Join(working, "remove.txt"), "before", 0o600)
			cmd := basetest.Command(t, "guildbotics", p.env, "run", "ask@bob", "--person", "alice", "topic=review", "value")
			cmd.Dir, cmd.Stdin = caller, strings.NewReader(message)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if err != nil || string(out) != "review output\n" {
				t.Fatalf("%v stdout %q stderr %q", err, out, &stderr)
			}
			mu.Lock()
			defer mu.Unlock()
			want := []string{"GET /health", "POST /commands/run", "GET /commands/runs/" + id}
			if !slices.Equal(paths, want) || !strings.Contains(stderr.String(), id) {
				t.Fatalf("requests %v, stderr %q", paths, &stderr)
			}
			if raw, err := os.ReadFile(filepath.Join(working, "input.txt")); err != nil || string(raw) != "original" {
				t.Errorf("caller file changed: %v", err)
			}
		})
	}
}

func TestCLIRunReportsRunnerWaitUntilClaimed(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ language, waiting, disabled, settings, offline string }{
		{"en", "Waiting for a runner", "none is enabled", "Settings → Machines", "none is connected"},
		{"ja", "待っています", "受け付けるランナーがない", "設定 → マシン", "接続されていない"},
	} {
		t.Run(test.language, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			polls := 0
			p := newCLIPeer(t, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch r.URL.Path {
				case "/health":
					fmt.Fprintf(w, `{"workspace_id":%q,"service_instance_id":"fixture","command_time":1}`, peerWorkspace)
				case "/commands/run":
					io.WriteString(w, `{"state":"running"}`)
				default:
					polls++
					switch polls {
					case 1:
						io.WriteString(w, `{"state":"running","wait_reason":"no_runner"}`)
					case 2, 3:
						io.WriteString(w, `{"state":"running","wait_reason":"runner_offline"}`)
					case 4:
						io.WriteString(w, `{"state":"running","wait_reason":"runner_unavailable"}`)
					default:
						io.WriteString(w, `{"state":"finished","status":200,"result":{"output":"done"}}`)
					}
				}
			})
			cmd := basetest.Command(t, "guildbotics", p.env.With("LANGUAGE", test.language), "run", "ask", "--person", "alice")
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			log := stderr.String()
			_, waits, _ := strings.Cut(log, "\n")
			disabled, waits, _ := strings.Cut(waits, "\n")
			offline, unavailable, _ := strings.Cut(waits, "\n")
			if err != nil || string(out) != "done\n" || strings.Count(waits, test.waiting) != 2 || !strings.Contains(unavailable, test.settings) ||
				!strings.Contains(disabled, test.disabled) || !strings.Contains(disabled, test.settings) ||
				!strings.Contains(offline, test.offline) || strings.Contains(offline, test.settings) {
				t.Fatalf("%v stdout %q stderr %q", err, out, log)
			}
		})
	}
}

func TestCLIResumeAndCancelDoNotReadWorkspaceOrStdin(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var requests []string
	p := newCLIPeer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, r.Method+" "+r.URL.Path)
		mu.Unlock()
		if r.Method == "GET" {
			io.WriteString(w, `{"state":"finished","status":200,"result":{"output":"previous output"}}`)
		} else {
			io.WriteString(w, `{"request_id":"saved.1"}`)
		}
	})
	env := p.env.With("GUILDBOTICS_WORKSPACE_ROOT", filepath.Join(p.env.Home, "unavailable"))
	for _, action := range []string{"--resume", "--cancel"} {
		cmd := basetest.Command(t, "guildbotics", env, "run", action, "fixture.1")
		input, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		defer input.Close()
		out, err := cmd.CombinedOutput()
		if err != nil || len(out) == 0 {
			t.Fatalf("%s: %v %s", action, err, out)
		}
		if action == "--resume" && (!bytes.Contains(out, []byte("previous output"))) {
			t.Fatalf("%q", out)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"GET /commands/runs/fixture.1", "POST /commands/runs/fixture.1/cancel"}; !slices.Equal(requests, want) {
		t.Fatalf("received %v, want %v", requests, want)
	}
}

func TestCLIResumeReportsTheCommandResultDecodeFailure(t *testing.T) {
	t.Parallel()
	p := newCLIPeer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/commands/runs/fixture.1" {
			t.Errorf("unexpected receipt request: %s %s", r.Method, r.URL.Path)
		}
		io.WriteString(w, `{"state":"finished","status":200,"result":{"output":42}}`)
	})
	cmd := basetest.Command(t, "guildbotics", p.env, "run", "--resume", "fixture.1")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.ExitCode() != 1 || len(out) != 0 ||
		!strings.Contains(stderr.String(), "Hub command result") || !strings.Contains(stderr.String(), "Go string") {
		t.Fatalf("resume: %v stdout %q stderr %q", err, out, stderr.String())
	}
}

func TestCLIServiceWritesOnlyOneRequestAndPreservesServerRefusals(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		args          []string
		path, payload string
	}{
		{[]string{"server", "stop"}, "/shutdown", `{"force":false,"reason":"stop"}`},
		{[]string{"server", "stop", "--force"}, "/shutdown", `{"force":true,"reason":"stop"}`},
		{[]string{"service", "start"}, "/scheduler/start", ""},
		{[]string{"service", "stop"}, "/scheduler/stop", `{"force":false}`},
	} {
		t.Run(strings.Join(test.args, " "), func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			requests := 0
			p := newCLIPeer(t, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				requests++
				mu.Unlock()
				body, _ := io.ReadAll(r.Body)
				if r.Method != "POST" || r.URL.Path != test.path || string(body) != test.payload {
					t.Errorf("%s %s %q", r.Method, r.URL.Path, body)
				}
				w.WriteHeader(http.StatusConflict)
				io.WriteString(w, `{"message":"サーバーは終了中です。"}`)
			})
			cmd := basetest.Command(t, "guildbotics", p.env, test.args...)
			out, err := cmd.CombinedOutput()
			exit, ok := err.(*exec.ExitError)
			mu.Lock()
			defer mu.Unlock()
			if !ok || exit.ExitCode() != 1 || requests != 1 || string(out) != "Error: サーバーは終了中です。\n" {
				t.Fatalf("requests %d, %v: %q", requests, err, out)
			}
		})
	}
}

func TestCLIProbeDistinguishesServingFromDraining(t *testing.T) {
	for _, phase := range []string{"preparing", "draining"} {
		p := newCLIPeer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/hub-status" {
				t.Error(r.URL.Path)
			}
			fmt.Fprintf(w, "{\"operation\":{\"phase\":%q}}", phase)
		})
		out, err := basetest.Command(t, "guildbotics", p.env, "server", "hub-probe", "--serving").CombinedOutput()
		if phase == "draining" {
			if err == nil || len(out) != 0 {
				t.Fatalf("draining probe: %v %s", err, out)
			}
		} else if err != nil || strings.TrimSpace(string(out)) != strconv.Itoa(os.Getpid()) {
			t.Fatalf("serving probe: %v %s", err, out)
		}
	}
}

func TestCLIStopAuthenticatesAndRecordsServiceIntentAtTheRunningPort(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	operations := []string{}
	stop := make(chan struct{})
	p := newCLIPeer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		operations = append(operations, r.Method+" "+r.URL.Path)
		mu.Unlock()
		switch r.URL.Path {
		case "/shutdown":
			var request struct {
				Force, Interrupt bool
				Reason           string
			}
			if err := json.UnmarshalRead(r.Body, &request, json.MatchCaseInsensitiveNames(true)); err != nil || request.Force || !request.Interrupt || request.Reason != "update" {
				t.Errorf("shutdown request %+v %v", request, err)
			}
			io.WriteString(w, `{"service_running":true}`)
			close(stop)
		case "/scheduler/status":
			io.WriteString(w, `{"scheduler":{"running":true,"state":"running"}}`)
		default:
			http.Error(w, "unexpected", 400)
		}
	})
	env := p.env.With("GUILDBOTICS_SERVER_PORT", "1")
	run := func(args ...string) string {
		t.Helper()
		out, err := basetest.Command(t, "guildbotics", env, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v %s", args, err, out)
		}
		return string(out)
	}
	if got := strings.TrimSpace(run("server", "hub-probe", "--ready")); got != strconv.Itoa(os.Getpid()) {
		t.Fatalf("probe pid %s", got)
	}
	if got := run("service", "status"); !strings.Contains(got, `"server_running":true`) || !strings.Contains(got, `"state":"running"`) {
		t.Fatalf("service status %s", got)
	}
	state := filepath.Join(p.env.Home, "maintenance", "service-state.json")
	env = env.With("GUILDBOTICS_HUB_SERVICE_STATE", state, "GUILDBOTICS_HUB_STOP_REASON", "update", "GUILDBOTICS_HUB_STOP_INTERRUPT", "1")
	cmd := basetest.Command(t, "guildbotics", env, "server", "stop")
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-stop:
	case err := <-done:
		t.Fatalf("stop exited before requesting shutdown: %v %s", err, &output)
	case <-t.Context().Done():
		t.Fatal("stop request was not received")
	}
	if holder, err := protocol.Running(p.data, "en"); err != nil || holder == nil {
		t.Fatalf("released the machine lock before the server stopped: %v", err)
	}
	p.release()
	if err := <-done; err != nil {
		t.Fatalf("%v %s", err, &output)
	}
	if raw, err := os.ReadFile(state); err != nil || string(raw) != `{"service_running":true}`+"\n" {
		t.Fatalf("stop intent %q %v", raw, err)
	}
	if got := run("server", "hub-probe"); got != "" {
		t.Errorf("probe reported a stale lock: %s", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(operations, []string{"GET /scheduler/status", "POST /shutdown"}) {
		t.Errorf("requests %v", operations)
	}
}

func TestCLIOpenGuidesRecoveryOfTheLocalHub(t *testing.T) {
	env := cliTestEnv(t)
	state := filepath.Join(env.Home, "state")
	root := filepath.Join(state, "guildbotics")
	marker := "update-from"
	switch runtime.GOOS {
	case "windows":
		root = filepath.Join(env.Home, ".guildbotics-hub")
		marker += ".exe"
	case "darwin":
		root = filepath.Join(env.Home, "Library", "Application Support", "GuildBotics")
	}
	port := freePort(t)
	machine := filepath.Join(env.Home, "machine")
	writeFixture(t, filepath.Join(protocol.CredentialsDir(filepath.Join(machine, "data"), port), protocol.OwnerTokenFile), peerToken, 0600)
	env = env.With("USERPROFILE", env.Home, "XDG_STATE_HOME", state, "GUILDBOTICS_HOME", machine,
		"GUILDBOTICS_SERVER_PORT", strconv.Itoa(port), "GUILDBOTICS_HUB_INSTANCE", "copy")
	writeFixture(t, filepath.Join(root, "Hub-copy", "builds", marker), "old", 0700)
	for _, lang := range []string{"ja", "en"} {
		cmd := basetest.Command(t, "guildbotics", env.With("LANGUAGE", lang), "open", "--print")
		out, err := cmd.CombinedOutput()
		if err == nil || cmd.ProcessState.ExitCode() != 1 || !strings.Contains(string(out), "scripts/hub-server.sh recover") ||
			!strings.Contains(string(out), base.T(lang, "cli.server.update_interrupted")) || strings.Contains(string(out), "hub-forward") {
			t.Errorf("%s: %v, %s", lang, err, out)
		}
	}
}

func TestCLIOpenProvesTheListenerAndPassesOneEntryLinkToTheBrowser(t *testing.T) {
	t.Parallel()
	if os.PathSeparator == '\\' {
		t.Skip("this fixture uses a Unix browser launcher")
	}
	const link = "http://127.0.0.1:1234/entry?code=fixture%20link"
	p := newCLIPeer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/session/links" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		raw, _ := io.ReadAll(r.Body)
		if string(raw) != `{"next":"/"}` {
			t.Errorf("entry link body %q", raw)
		}
		fmt.Fprintf(w, `{"url":%q}`, link)
	})
	if out, err := basetest.Command(t, "guildbotics", p.env, "open", "--print").CombinedOutput(); err != nil || string(out) != link+"\n" {
		t.Fatalf("print link %v: %q", err, out)
	}
	bin := filepath.Join(p.env.Home, "browser")
	received := filepath.Join(p.env.Home, "arguments")
	for _, name := range []string{"open", "xdg-open"} {
		writeFixture(t, filepath.Join(bin, name), "#!/bin/sh\nprintf '%s\\n' \"$#\" \"$1\" >\"$FIXTURE_BROWSER_ARGS\"\n", 0o700)
	}
	env := p.env.With("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"), "FIXTURE_BROWSER_ARGS", received)
	if out, err := basetest.Command(t, "guildbotics", env, "open").CombinedOutput(); err != nil || len(out) != 0 {
		t.Fatalf("browser %v: %q", err, out)
	}
	if raw, err := os.ReadFile(received); err != nil || string(raw) != "1\n"+link+"\n" {
		t.Fatalf("browser arguments %q: %v", raw, err)
	}
}

func TestDiagnosticsOnClientAndStoppedHub(t *testing.T) {
	t.Parallel()
	f := servertest.New(t, servertest.Options{})
	handler := f.API.Handler()
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Host = strings.TrimPrefix(servertest.Origin, "http://")
		handler.ServeHTTP(w, r)
	}))
	defer hub.Close()
	port := hub.Listener.Addr().(*net.TCPAddr).Port
	env := cliTestEnv(t)
	root := filepath.Join(env.Home, "machine")
	env = env.With("GUILDBOTICS_HOME", root, protocol.PortEnv, strconv.Itoa(port), "LANGUAGE", "en")
	grant := func(role auth.Role) {
		key := base64.StdEncoding.EncodeToString([]byte("\x00\x00\x00\x0bssh-ed25519\x00\x00\x00\x20" + strings.Repeat(string(role[0]), 32)))
		code, result, err := f.Auth.Apply(key, string(role))
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Auth.Decide(code, []auth.Role{role}); err != nil {
			t.Fatal(err)
		}
		_, credential, err := f.Auth.Redeem(<-result)
		if err != nil {
			t.Fatal(err)
		}
		writeFixture(t, filepath.Join(protocol.CredentialsDir(filepath.Join(root, "data"), port), protocol.OwnerTokenFile), credential, 0600)
	}
	grant(auth.Owner)
	id := strings.Repeat("a", 32)
	lease, err := environment.PrepareRunFiles(f.Data(), id)
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, filepath.Join(lease.Path, "a&b"), "private", 0600)
	lease.Release()
	if err := base.NewSharedWrites(filepath.Join(f.Root, "identity"), f.Workspace()).Transaction(func(w *base.Writer) error {
		_, err := observability.OpenRunStore(f.Workspace()).Start(w, observability.RunRecord{RunID: "judged-run", WorkKind: "chat", WorkIdentity: observability.WorkIdentity{"service": "judged-service"},
			MemberID: "alex", DeviceID: "device", ExecutionMode: observability.Autonomous, StartedAt: "2026-01-01T00:00:00Z", Status: observability.Running}, observability.Redactor{})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{id, strings.Repeat("b", 32)} {
		writeFixture(t, filepath.Join(f.Workspace(), ".guildbotics/local/run/required-io", key+".json"), `{"source":"chat","trace_id":"judged-run","timestamp":"2026-01-01T00:00:00Z","payload":{"evaluation_id":"`+key+`","input":{"state":{"thread_context":"private"}},"selection":{"route":"agent"}}}`, 0600)
	}
	file := filepath.Join(t.TempDir(), "out")
	local := env.With("GUILDBOTICS_HOME", filepath.Dir(f.Data()), "GUILDBOTICS_WORKSPACE_ROOT", f.Workspace())
	for _, tc := range []struct {
		binary string
		env    basetest.Env
		flags  []string
	}{
		{"client", env, nil},
		{"guildbotics", local, nil},
		{"guildbotics", local.With("GUILDBOTICS_WORKSPACE_ROOT", "/unselected"), []string{"--workspace", f.Workspace()}},
	} {
		for _, args := range [][]string{{"traces"}, {"system"}, {"trace", id, "--kind", "io"}, {"decisions", "--source", "chat"}, {"decisions", "export", "--evaluation-id", id, "--evaluation-id", strings.Repeat("b", 32), "--output", file}, {"file", id, "a&b", "--output", file}} {
			out, err := basetest.Command(t, tc.binary, tc.env, append(append([]string{"diagnostics"}, tc.flags...), args...)...).CombinedOutput()
			if err != nil || bytes.Contains(out, []byte("private")) || len(out) == 0 {
				t.Errorf("%s %v %v %v %s", tc.binary, tc.flags, args, err, out)
				continue
			}
			if args[0] == "decisions" && !bytes.Contains(out, []byte(id)) {
				t.Fatal("missing decision")
			}
			if args[0] == "decisions" && args[1] == "--source" && !bytes.Contains(out, []byte("judged-service")) {
				t.Fatalf("the service of the judged chat is missing: %s", out)
			}
			if slices.Contains(args, "--output") {
				data, err := os.ReadFile(file)
				want := 1
				if args[0] == "decisions" {
					want = 2
				}
				if err != nil || bytes.Count(data, []byte("private")) != want {
					t.Fatalf("missing output %v", args)
				}
				os.Remove(file)
			}
		}
	}
	deny := func(binary string, e basetest.Env, key string) {
		out, err := basetest.Command(t, binary, e, "diagnostics", "traces").CombinedOutput()
		if err == nil || !strings.Contains(string(out), base.T("en", key)) {
			t.Fatalf("denial: %s", out)
		}
	}
	deny("guildbotics", local.With("GUILDBOTICS_RESOLVED_GUEST", "/resolved"), "cli.server.role_missing_owner")
	deny("client", env.With("GUILDBOTICS_RESOLVED_GUEST", "/resolved"), "cli.server.role_missing_owner")
	for _, bad := range []string{`{"private":`, `{"timestamp":"private","payload":{"evaluation_id":"` + id + `","selection":{}}}`} {
		writeFixture(t, filepath.Join(f.Workspace(), ".guildbotics/local/run/required-io", id+".json"), bad, 0600)
		for _, args := range [][]string{{"diagnostics", "decisions"}, {"diagnostics", "decisions", "export", "--evaluation-id", id, "--output", file}} {
			cmd := basetest.Command(t, "guildbotics", local, args...)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			if out, err := cmd.Output(); err == nil || len(out) != 0 || !strings.Contains(stderr.String(), id) || strings.Contains(stderr.String(), "private") {
				t.Error("expected only safe record identification on stderr")
			}
		}
	}
	grant(auth.Member)
	deny("client", env, "cli.server.machine_role")
}

func TestCLIServiceWaitsForWorkBeyondRequestTimeout(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"start", "stop"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			p := newCLIPeer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/scheduler/"+action {
					t.Errorf("unexpected path %s", r.URL.Path)
				}
				select {
				case <-time.After(11 * time.Second):
					io.WriteString(w, "{}")
				case <-r.Context().Done():
					t.Error("client left before work finished")
				}
			})
			if out, err := basetest.Command(t, "guildbotics", p.env, "service", action).CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
		})
	}
}

func TestRunnerUsesTheRequestedWorkDirectory(t *testing.T) {
	t.Parallel()
	peer := newCLIPeer(t, func(_ http.ResponseWriter, r *http.Request) { t.Error(r.URL.Path) })
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/me" || r.Header.Get("Authorization") != "Bearer fixture" {
			t.Error(r.URL.Path)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		io.WriteString(w, `{"kind":"runner"}`)
	}))
	defer service.Close()
	work := filepath.Join(peer.env.Home, "busy")
	lock, err := base.TryLock(filepath.Join(work, "runner.lock"))
	if err != nil || lock == nil {
		t.Fatal(err)
	}
	defer lock.Release()
	env := peer.env.With("GUILDBOTICS_RUNNER_TOKEN", "fixture", "GUILDBOTICS_RUNNER_URL", "invalid")
	cmd := basetest.Command(t, "guildbotics", env, "runner", "--url", service.URL, "--work-dir", work)
	if out, err := cmd.CombinedOutput(); err == nil || !bytes.Contains(out, []byte(work)) {
		t.Fatalf("%v: %s", err, out)
	}
}

func TestCLIRunReportsHealthFailures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, want string }{
		{"refused", "Could not read the GuildBotics server status (/health). HTTP 503 Service Unavailable"},
		{"disconnected", "The GuildBotics server status request (/health) failed with Get "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newCLIPeer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/health" {
					t.Errorf("unexpected request: %s", r.URL.Path)
				}
				if tc.name == "disconnected" {
					panic(http.ErrAbortHandler)
				}
				w.WriteHeader(http.StatusServiceUnavailable)
				io.WriteString(w, "broken")
			})
			cmd := basetest.Command(t, "guildbotics", p.env, "run", "probe@alice")
			var diag bytes.Buffer
			cmd.Stderr = &diag
			out, err := cmd.Output()
			if err == nil || cmd.ProcessState.ExitCode() != 1 || len(out) != 0 || !strings.Contains(diag.String(), tc.want) ||
				(tc.name == "disconnected" && !strings.Contains(diag.String(), "/-/guildbotics/api/health")) {
				t.Fatalf("%v stdout %q stderr %q", err, out, &diag)
			}
		})
	}
}

func TestCLIRunResumesAfterReceiptFailure(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var id string
	var requests []string
	p := newCLIPeer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		requests = append(requests, r.Method+" "+r.URL.Path)
		switch r.URL.Path {
		case "/health":
			fmt.Fprintf(w, `{"workspace_id":%q,"service_instance_id":"fixture","command_time":1}`, peerWorkspace)
		case "/commands/run":
			var request protocol.RunRequest
			if err := json.UnmarshalRead(r.Body, &request); err != nil || request.RequestID == nil {
				t.Error("missing receipt")
				return
			}
			id = *request.RequestID
			io.WriteString(w, `{"state":"running"}`)
		default:
			if len(requests) == 3 {
				w.WriteHeader(http.StatusConflict)
				io.WriteString(w, `{"message":"   "}`)
				return
			}
			io.WriteString(w, `{"state":"finished","status":200,"result":{"output":"done"}}`)
		}
	})
	cmd := basetest.Command(t, "guildbotics", p.env, "run", "probe@alice")
	var diag bytes.Buffer
	cmd.Stderr = &diag
	out, err := cmd.Output()
	mu.Lock()
	receipt := id
	mu.Unlock()
	if err == nil || cmd.ProcessState.ExitCode() != 1 || len(out) != 0 || receipt == "" || !strings.Contains(diag.String(), "--resume "+receipt) || !strings.Contains(diag.String(), "HTTP 409 Conflict") {
		t.Fatalf("%v stdout %q stderr %q", err, out, &diag)
	}
	out, err = basetest.Command(t, "guildbotics", p.env, "run", "--resume", receipt).CombinedOutput()
	mu.Lock()
	defer mu.Unlock()
	get := "GET /commands/runs/" + receipt
	if err != nil || string(out) != "done\n" || !slices.Equal(requests, []string{"GET /health", "POST /commands/run", get, get}) {
		t.Fatalf("resume: %v %q requests %v", err, out, requests)
	}
}
