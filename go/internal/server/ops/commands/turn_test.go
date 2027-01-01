package commands

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/choicetest"
	"guildbotics/go/internal/environment/host"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/server/ops/toollogin"
	"guildbotics/go/internal/vm"
	"guildbotics/go/internal/wire"
)

type withSyntheticKey struct{}

func (withSyntheticKey) Read() (string, bool, error) {
	return base64.StdEncoding.EncodeToString(make([]byte, 32)), true, nil
}

func (withSyntheticKey) Create(string) error { return errors.New("fixture already has a key") }

type turnResponse struct {
	code   int
	result turnResponseResult
	err    error
}

type turnResponseResult struct {
	ID      string            `json:"id"`
	Text    string            `json:"text"`
	Grant   string            `json:"turn_grant"`
	Env     map[string]string `json:"env"`
	Refusal string            `json:"refusal"`
	Files   map[string]string `json:"turn_files"`
	// SessionID is a saved conversation's.
	SessionID string `json:"provider_session_id"`
	UpdatedAt string `json:"updated_at"`
}

func testHostTurns(t *testing.T, ctx context.Context, tool toollogin.Tool, prepare func(context.Context, string, string) (vm.Boot, toollogin.Private, error), configure ...func(*turns)) (*toollogin.Loan, func(context.Context, string, string) turnResponse) {
	t.Helper()
	root := t.TempDir()
	service := grokService(t, root, tool, prepare)
	loan, err := service.OpenLoan(root, tool, "en", environment.HubMachine, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(loan.Close)
	ctx, cancel := context.WithCancel(ctx)
	broker := host.NewNativeBroker(ctx, host.Invocation{PersonID: "probe"},
		func(context.Context, []string, string, host.Invocation) host.MemberResult { return host.MemberResult{} }, nil)
	t.Cleanup(broker.Close)
	tasks := &turns{ctx: ctx, workspace: root, lang: "en", loans: map[string]*toollogin.Loan{"grok": loan},
		broker: broker, released: make(chan struct{})}
	w, err := host.OpenWindow(tasks.call, broker)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); w.Close() })
	tasks.window = w
	for _, c := range configure {
		c(tasks)
	}
	tasks.prepare(&environment.Shape{
		WorkMounts: map[string]bool{"/work": true, "/work/secret": false},
		Mounts:     []vm.Mount{{Guest: "/work"}, {Guest: "/work/secret", Readonly: true}},
	})
	return loan, turnCaller(w.Guest())
}

func grokService(t *testing.T, root string, tool toollogin.Tool, prepare func(context.Context, string, string) (vm.Boot, toollogin.Private, error)) *toollogin.Service {
	t.Helper()
	service := &toollogin.Service{Data: filepath.Join(root, "data"), Package: choicetest.Package(t, ""),
		Keychain: withSyntheticKey{}, Log: slog.New(slog.DiscardHandler), Prepare: prepare}
	choicetest.ChooseAll(t, service.Data, service.Package)
	doc, _ := json.Marshal(map[string]any{"fixture-account": map[string]any{
		"key": "synthetic-access", "refresh_token": "synthetic-refresh", "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
	}})
	err := config.SealCredentials(config.DeviceKey{MachineRoot: root, Keychain: withSyntheticKey{}},
		filepath.Join(service.Data, "agent_environment", "grok", "login.sealed"), "grok:default:grok-oidc",
		config.CredentialFiles{tool.Provision.Auth: doc})
	if err != nil {
		t.Fatal(err)
	}
	return service
}

func turnCaller(window environment.Window) func(context.Context, string, string) turnResponse {
	return func(ctx context.Context, op, data string) turnResponse {
		req, err := http.NewRequestWithContext(ctx, "POST", fmt.Sprintf("http://127.0.0.1:%d/host/%s", window.Port, op), strings.NewReader(data))
		if err != nil {
			return turnResponse{err: err}
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+window.Token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return turnResponse{err: err}
		}
		defer res.Body.Close()
		var body struct {
			Result turnResponseResult `json:"result"`
		}
		err = json.UnmarshalRead(res.Body, &body)
		return turnResponse{code: res.StatusCode, result: body.Result, err: err}
	}
}

func TestHostTurnsWaitForReleaseAndRejectDirectoriesOutsideTheWorkMount(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tool, _ := toollogin.Find("grok")
	_, call := testHostTurns(t, ctx, tool, nil)
	for _, cwd := range []string{"/workspace", "/work/secret", "/work/../elsewhere", "//work", "relative"} {
		value := call(ctx, "begin_turn", fmt.Sprintf(`{"tool":"grok","cwd":%q}`, cwd))
		if value.err != nil || value.code != http.StatusForbidden {
			t.Fatalf("begin_turn with cwd %q: status = %d, error = %v", cwd, value.code, value.err)
		}
	}
	const begin = `{"tool":"grok","cwd":"/work/sub/./dir"}`
	first := call(ctx, "begin_turn", begin)
	if first.err != nil || first.code != http.StatusOK || first.result.Grant == "" {
		t.Fatalf("first turn: status = %d, error = %v", first.code, first.err)
	}
	waiting, stopWaiting := context.WithCancel(ctx)
	waited := make(chan turnResponse, 1)
	go func() { waited <- call(waiting, "begin_turn", begin) }()
	stopWaiting()
	if err := (<-waited).err; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled waiter: %v", err)
	}
	next := make(chan turnResponse, 1)
	go func() { next <- call(ctx, "begin_turn", begin) }()
	if reply := call(ctx, "end_turn", `{"turn_grant":"incorrect"}`); reply.err != nil || reply.code != http.StatusForbidden {
		t.Fatalf("end_turn with an invalid grant: status = %d, error = %v", reply.code, reply.err)
	}
	if ended := call(ctx, "end_turn", fmt.Sprintf(`{"turn_grant":%q}`, first.result.Grant)); ended.err != nil || ended.code != http.StatusOK {
		t.Fatalf("first end_turn: status = %d, error = %v", ended.code, ended.err)
	}
	second := <-next
	if second.err != nil || second.code != http.StatusOK || second.result.Grant == first.result.Grant || second.result.Grant == "" {
		t.Fatalf("next turn: status = %d, error = %v", second.code, second.err)
	}
	if ended := call(ctx, "end_turn", fmt.Sprintf(`{"turn_grant":%q}`, second.result.Grant)); ended.err != nil || ended.code != http.StatusOK {
		t.Fatalf("second end_turn: status = %d, error = %v", ended.code, ended.err)
	}
}

func TestHostEndTurnReturnsLoginRefusalAndRevokesGrant(t *testing.T) {
	t.Parallel()
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer synthetic-access" {
			t.Error("the gateway did not send the loaned request to the provider")
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(provider.Close)
	tool, _ := toollogin.Find("grok")
	tool.Provision.Broker.Upstream = provider.URL
	ctx := t.Context()
	loan, call := testHostTurns(t, ctx, tool, func(context.Context, string, string) (vm.Boot, toollogin.Private, error) {
		return vm.Boot{}, nil, errors.New("synthetic refresh could not start")
	})
	mounts, err := loan.Mounts(false)
	if err != nil {
		t.Fatal(err)
	}
	begin := call(ctx, "begin_turn", `{"tool":"grok","cwd":"/work"}`)
	if begin.err != nil || begin.code != http.StatusOK || begin.result.Grant == "" {
		t.Fatalf("begin_turn status = %d, error = %v", begin.code, begin.err)
	}
	var standIn string
	for _, mount := range mounts {
		if mount.Guest != begin.result.Env[tool.Provision.RootEnv] {
			continue
		}
		data, err := os.ReadFile(filepath.Join(mount.Host, "stand-in.json"))
		if err != nil {
			t.Fatal(err)
		}
		var auth struct {
			AccessToken string `json:"access_token"`
		}
		if err := json.Unmarshal(data, &auth); err != nil {
			t.Fatal("could not decode the stand-in document")
		}
		standIn = auth.AccessToken
		break
	}
	if standIn == "" {
		t.Fatal("begin_turn did not publish a mounted stand-in")
	}
	path := fmt.Sprintf("http://127.0.0.1:%d/v1/models", loan.Port())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+standIn)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var rejection struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	want := base.T("en", "intelligences.agent_environment.tool.refresh_failed_browser", "tool", tool.Label)
	if err := json.UnmarshalRead(res.Body, &rejection); err != nil || res.StatusCode != http.StatusUnauthorized || rejection.Error.Message != want {
		t.Fatalf("provider refusal status = %d, error = %v, localized rejection = %t", res.StatusCode, err, rejection.Error.Message == want)
	}

	endArgs := fmt.Sprintf(`{"turn_grant":%q}`, begin.result.Grant)
	ended := call(ctx, "end_turn", endArgs)
	if ended.err != nil || ended.code != http.StatusOK || ended.result.Refusal != want {
		t.Fatalf("end_turn status = %d, error = %v, localized refusal = %t", ended.code, ended.err, ended.result.Refusal == want)
	}
	replayed := call(ctx, "end_turn", endArgs)
	if replayed.err != nil || replayed.code != http.StatusForbidden {
		t.Fatalf("replayed end_turn status = %d, error = %v", replayed.code, replayed.err)
	}
}

func TestInferenceAcquisitionWaitsForTheOldestRequestInTheModelWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		windows := rateWindows{calls: make(map[string][]time.Time)}
		before := time.Now()
		if !windows.acquire(t.Context(), "fixture-model", 1) || !windows.acquire(t.Context(), "different-model", 1) ||
			time.Since(before) != 0 {
			t.Fatal("first calls were throttled")
		}
		if !windows.acquire(t.Context(), "fixture-model", 1) || time.Since(before) != time.Minute {
			t.Fatal("the next request did not wait one sliding window")
		}
	})
}

func turnCA(t *testing.T, turn turnResponseResult) *x509.CertPool {
	t.Helper()
	// Each work area has its own home. Codex denies its state below it.
	ca := turn.Env["NODE_EXTRA_CA_CERTS"]
	if path.Dir(ca) != environment.GuestHome || turn.Env["SSL_CERT_FILE"] != ca || turn.Env["REQUESTS_CA_BUNDLE"] != ca {
		t.Fatalf("gateway CA is not in the work area's home: %q", ca)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(turn.Files[ca])) {
		t.Fatal("missing turn CA")
	}
	return roots
}

func TestRefusedGatewayRouteIsRecordedInCommandTrace(t *testing.T) {
	t.Parallel()
	t.Run("model", func(t *testing.T) {
		checkRefusedGatewayRoute(t, wire.ResolvedBrain{Kind: wire.ResolvedBrainKindModel, Definition: wire.ResolvedBrainDefinition{"model_class": []byte(`"openai"`)}})
	})
	t.Run("codex", func(t *testing.T) {
		checkRefusedGatewayRoute(t, wire.ResolvedBrain{Kind: wire.ResolvedBrainKindAiCli, Definition: wire.ResolvedBrainDefinition{"adapter": []byte(`"codex"`)}})
	})
}

func checkRefusedGatewayRoute(t *testing.T, brain wire.ResolvedBrain) {
	var warnings bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&warnings, &slog.HandlerOptions{Level: slog.LevelWarn}))
	root := t.TempDir()
	diagnostics := observability.NewRecorder(log).Diagnostics(root)
	trace := observability.OpenTrace(diagnostics, "command")
	started := Started{trace: trace, setting: Setting{Workspace: root, Log: log}, runner: &Runner{
		ToolLogin: &toollogin.Service{Log: log, Data: filepath.Join(root, "data"), Keychain: withSyntheticKey{}},
		Inherited: func(string) (string, bool) { return "synthetic", true },
	}}
	choicetest.Choose(t, started.runner.ToolLogin.Data, "", "codex")
	guest := wire.ResolvedGuestJson{Brains: wire.ResolvedGuestJsonBrains{"primary": brain}}
	if brain.Kind == wire.ResolvedBrainKindAiCli {
		started.runner.MemberHandler = func(string, *environment.GuestProcesses) host.Handler { return nil }
		payload := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"exp":%d}`, time.Now().Add(time.Hour).Unix())))
		doc := []byte(fmt.Sprintf(`{"tokens":{"access_token":"fixture.%s.synthetic","refresh_token":"synthetic"}}`, payload))
		err := config.SealCredentials(config.DeviceKey{MachineRoot: root, Keychain: withSyntheticKey{}},
			filepath.Join(started.runner.ToolLogin.Data, "agent_environment", "codex", "login.sealed"),
			"codex:default:codex-chatgpt", config.CredentialFiles{"auth.json": doc})
		if err != nil {
			t.Fatal(err)
		}
	}
	session, closeSession, err := started.commandSession(t.Context(), environment.Command{Workspace: root}, &guest, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer closeSession()
	origin, token, path := strings.TrimSuffix(guest.InferenceUrls["openai"], "/v1"), guest.InferenceKeys["openai"], "/not-allowed"
	client := http.DefaultClient
	if brain.Kind == wire.ResolvedBrainKindAiCli {
		session.Prepared(&environment.Shape{WorkMounts: map[string]bool{"/work": true}})
		begin := turnCaller(session.Window)(t.Context(), "begin_turn", `{"tool":"codex","cwd":"/work"}`)
		if begin.err != nil || begin.code != http.StatusOK {
			t.Fatalf("begin_turn: %d, %v", begin.code, begin.err)
		}
		env := begin.result.Env
		origin = strings.TrimSuffix(env["GUILDBOTICS_CODEX_BASE_URL"], "/backend-api")
		token = env["CODEX_CONNECTORS_TOKEN"]
		path = "/backend-api/codex/analytics-events/events"
		roots := turnCA(t, begin.result)
		client = &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: "host.microsandbox.internal"}}}
		defer client.CloseIdleConnections()
	}
	origin = strings.Replace(origin, "host.microsandbox.internal", "127.0.0.1", 1)
	req, err := http.NewRequestWithContext(t.Context(), "POST", origin+path+"?hidden=query", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden || warnings.Len() != 0 {
		t.Errorf("status %d, server warnings %d bytes", res.StatusCode, warnings.Len())
	}
	event, err := diagnostics.Event(trace.ID(), "gateway.route_refused")
	payload, _ := event["payload"].(map[string]any)
	if err != nil || payload["method"] != "POST" || payload["path"] != path {
		t.Fatalf("missing refused route in command trace: %v", err)
	}
}
