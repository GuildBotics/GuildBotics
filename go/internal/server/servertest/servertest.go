// Package servertest is the server's API on in-memory connections, over
// temporary directories, for the tests of the server's entries.
package servertest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/ops/auth"
	"guildbotics/go/internal/server/ops/commands"
	opsenvironment "guildbotics/go/internal/server/ops/environment"
	"guildbotics/go/internal/server/ops/memberruns"
	"guildbotics/go/internal/vm"
)

// Port is the fixture's port, which its requests name.
const Port = 8765

// Origin is the fixture server's own origin.
const Origin = "http://127.0.0.1:8765"

// Keys is what the test's keychain does when read.
type Keys int

const (
	// Fixed holds the fixture's key.
	Fixed Keys = iota
	// Locked fails as a locked keychain does.
	Locked
	// Untouchable fails the test that reads it.
	Untouchable
)

// TestKeychain is the machine's keychain as the test needs it at the moment.
type TestKeychain struct {
	t    testing.TB
	mu   sync.Mutex
	keys Keys
}

// Set makes the keychain do keys from now on.
func (k *TestKeychain) Set(keys Keys) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.keys = keys
}

func (k *TestKeychain) Read() (string, bool, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	switch k.keys {
	case Fixed:
		return "ExMTExMTExMTExMTExMTExMTExMTExMTExMTExMTExM=", true, nil
	case Locked:
		return "", false, errors.New("the keychain is locked")
	}
	k.t.Error("the keychain must not be read")
	return "", false, errors.New("the keychain must not be read")
}

func (k *TestKeychain) Create(string) error {
	k.t.Error("the fixture's key exists")
	return errors.New("the fixture's key exists")
}

// Options change the fixture's server.
type Options struct {
	SSH    auth.SSH
	Backup func(context.Context, string, bool) error
	// NoWorkspace selects no workspace.
	NoWorkspace bool
	BuildClient func(ctx context.Context, system string) error
	// HubExecutable identifies the fixture's running build.
	HubExecutable string
	// UI is the build of the screens, "" for none.
	UI string
	// CodeHost embeds a code host whose Git hooks call HookPaths.
	CodeHost  bool
	HookPaths []string
	// Now is the server's clock; time.Now by default.
	Now                func() time.Time
	SchedulerTick      func(time.Duration) <-chan time.Time
	MemberTimeout      time.Duration
	ChatTransport      http.RoundTripper
	ConfigWriteTimeout time.Duration
	// Guest stands in for the microVM commands run in, such as an
	// envtest.Guest; without one, a run fails as a microVM that cannot
	// start. Package is the Python package the runs use.
	Guest   environment.Guest
	Package string
	// NoEnvironmentStandIn lets workspace preflight report an unavailable runtime.
	NoEnvironmentStandIn bool
	// Runtime is what the environment is read with, holding the snapshots the
	// workspace has.
	Runtime *vm.Runtime
	// Inherited supplies the fixture server’s environment for configured keys.
	Inherited func(string) (string, bool)
	// HoldAwake keeps the machine awake while a command runs; nothing by
	// default.
	HoldAwake func() func()
	// MemberRuns places each run through the Hub's member-run queue, kept
	// as the fixture's MemberRuns, once a code host is attached.
	MemberRuns bool
}

// HostLanguage and HostTimeZone are what the fixture's host tells a
// command's guest of its UI language and time zone.
const (
	HostLanguage = "ja_JP"
	HostTimeZone = "Asia/Tokyo"
)

// ErrNoRuntime is why the fixture's environment reads no image.
var ErrNoRuntime = errors.New("this test holds no microVM runtime")

// MachineName is the name the fixture's machine identity is created with.
const MachineName = "fernhill"

// Fixture is a server's API over a temporary root holding workspace/,
// home/, identity/ and machine/data/.
type Fixture struct {
	Root  string
	API   *api.API
	Auth  *auth.Auth
	Keys  *TestKeychain
	Token string
	// Client reaches the server whatever the URL.
	Client *http.Client
	// MemberRuns is the Hub's member-run queue, if the options asked for
	// one.
	MemberRuns *memberruns.Hub
}

// New is a fixture whose server selected the workspace.
func New(t *testing.T, opts Options) *Fixture {
	t.Helper()
	// TEMP can hold an 8.3 name on Windows, which the product spells in full.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"workspace", "home", "identity", "machine/data"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	f := &Fixture{Root: root, Keys: &TestKeychain{t: t}}
	data := f.Data()
	if f.Auth, err = auth.Open(data, Port, now); err != nil {
		t.Fatal(err)
	}
	workspace := f.Workspace()
	if opts.NoWorkspace {
		workspace = ""
	}
	holdAwake := opts.HoldAwake
	if holdAwake == nil {
		holdAwake = func() func() { return func() {} }
	}
	if opts.MemberRuns {
		if f.MemberRuns, err = memberruns.Open(filepath.Join(data, memberruns.PlacementsFile), nil); err != nil {
			t.Fatal(err)
		}
	}
	f.API = api.New(api.Options{
		SSH:    opts.SSH,
		Backup: opts.Backup, BuildClient: opts.BuildClient,
		MemberRuns: f.MemberRuns,
		Auth:       f.Auth, Data: data, IdentityRoot: filepath.Join(root, "identity"), MachineName: MachineName, UI: opts.UI,
		InstanceID: "instance", HubExecutable: opts.HubExecutable, Keychain: f.Keys, Workspace: workspace,
		CodeHost: opts.CodeHost, HookPaths: opts.HookPaths, Now: now, SchedulerTick: opts.SchedulerTick,
		MemberTimeout: opts.MemberTimeout, ChatTransport: opts.ChatTransport,
		ConfigWriteTimeout: opts.ConfigWriteTimeout,
		Commands: &commands.Runner{
			Guest: func(context.Context) (environment.Guest, error) {
				if opts.Guest == nil {
					return nil, errors.New("this test runs no guest")
				}
				return opts.Guest, nil
			},
			HoldAwake: holdAwake, Inherited: opts.Inherited,
			Package: opts.Package, Home: filepath.Join(root, "home"),
			HostLocale: func(context.Context) (string, string) { return HostLanguage, HostTimeZone },
		},
		// The runtime is the guest's stand-in, ready and holding the
		// workspace's snapshot; it holds no image.
		Environment: &opsenvironment.Service{
			Data: data, IdentityRoot: filepath.Join(root, "identity"), Home: filepath.Join(root, "home"),
			Package: opts.Package, StandIn: !opts.NoEnvironmentStandIn && opts.Runtime == nil,
			Runtime: func(context.Context) (*vm.Runtime, error) {
				if opts.Runtime != nil {
					return opts.Runtime, nil
				}
				return nil, ErrNoRuntime
			},
			Log: slog.New(slog.DiscardHandler),
		},
	})
	token, err := os.ReadFile(f.Auth.OwnerTokenPath())
	if err != nil {
		t.Fatal(err)
	}
	f.Token = strings.TrimSpace(string(token))
	f.Client = basetest.ServeInMemory(t, f.API.Handler())
	return f
}

// Workspace is the fixture's workspace.
func (f *Fixture) Workspace() string { return filepath.Join(f.Root, "workspace") }

// Data is the machine's own records.
func (f *Fixture) Data() string { return filepath.Join(f.Root, "machine", "data") }

// Request is a request to the server for path, with body as JSON unless it
// is a string, and the headers given in pairs.
func (f *Fixture) Request(t *testing.T, method, path string, body any, headers ...string) *http.Request {
	t.Helper()
	var reader io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		reader = strings.NewReader(b)
	default:
		text, err := json.Marshal(b)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(text)
	}
	request, err := http.NewRequestWithContext(t.Context(), method, Origin+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		request.Header.Set(headers[i], headers[i+1])
	}
	return request
}

// Response is what the server answered.
type Response struct {
	Status int
	Header http.Header
	Body   []byte
}

// JSON is the body read as JSON.
func (r Response) JSON(t *testing.T) map[string]any {
	t.Helper()
	var value map[string]any
	if err := json.Unmarshal(r.Body, &value); err != nil {
		t.Fatalf("%d %q: %v", r.Status, r.Body, err)
	}
	return value
}

// Do sends request.
func (f *Fixture) Do(t *testing.T, request *http.Request) Response {
	t.Helper()
	response, err := f.Client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return Response{response.StatusCode, response.Header, body}
}

// Call sends a request as the owner, with the owner token.
func (f *Fixture) Call(t *testing.T, method, path string, body any, headers ...string) Response {
	t.Helper()
	return f.Do(t, f.Request(t, method, path, body, append([]string{"Authorization", "Bearer " + f.Token}, headers...)...))
}

// RunService starts the scheduler through its owner API and makes sure
// its workers are drained before the fixture and its code host close.
func (f *Fixture) RunService(t *testing.T) map[string]any {
	t.Helper()
	t.Cleanup(func() { f.API.StopService(true, false) })
	started := f.Call(t, "POST", api.Prefix+"/scheduler/start", map[string]any{})
	if started.Status != http.StatusOK {
		t.Fatalf("scheduler start: %d %s", started.Status, started.Body)
	}
	return started.JSON(t)
}

// AppToken is a token the owner consented to for the app client, as the
// CLI of another machine holds it.
func (f *Fixture) AppToken(t *testing.T, client string) string {
	t.Helper()
	hash := sha256.Sum256([]byte(client))
	key := base64.StdEncoding.EncodeToString(append([]byte("\x00\x00\x00\x0bssh-ed25519\x00\x00\x00\x20"), hash[:]...))
	code, r, err := f.Auth.Apply(key, client)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Auth.Decide(code, []auth.Role{auth.Member}); err != nil {
		t.Fatal(err)
	}
	_, token, err := f.Auth.Redeem(<-r)
	if err != nil {
		t.Fatal(err)
	}
	return token
}
