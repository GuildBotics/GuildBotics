package toollogin

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/choicetest"
	"guildbotics/go/internal/environment/host"
	"guildbotics/go/internal/vm"
)

type syntheticKeychain struct{}

func (syntheticKeychain) Read() (string, bool, error) {
	return base64.StdEncoding.EncodeToString(make([]byte, 32)), true, nil
}

func (syntheticKeychain) Create(string) error { return errors.New("synthetic key already exists") }

func syntheticFiles(t Tool, now time.Time) config.CredentialFiles {
	return accountFiles(t, "synthetic-device-login", now.Add(time.Hour))
}

func accountFiles(t Tool, marker string, expiry time.Time) config.CredentialFiles {
	b := t.Provision.Broker
	paths := func(name []string) []string {
		out := append([]string{}, name...)
		for i, entry := range out {
			if entry == "*" {
				out[i] = "fixture-account"
			}
		}
		return out
	}
	document := map[string]any{}
	private := []string{"not_lent"}
	if len(b.Access) > 0 && b.Access[0] == "*" {
		private = []string{"fixture-account", "not_lent"}
	}
	putField(document, private, "synthetic-private-field")
	var access = marker
	var expires any = expiry.UnixMilli()
	if b.ExpiryFormat == "jwt" {
		payload, _ := json.Marshal(map[string]any{"exp": expiry.Unix(), "private_claim": "synthetic-private-claim"})
		access = "fixture." + base64.RawURLEncoding.EncodeToString(payload) + "." + marker
		expires = access
	} else if b.ExpiryFormat == "rfc3339" {
		expires = expiry.UTC().Format(time.RFC3339)
	}
	putField(document, paths(b.Access), access)
	if len(b.Expires) > 0 {
		putField(document, paths(b.Expires), expires)
	}
	if len(b.RefreshToken) > 0 {
		putField(document, paths(b.RefreshToken), "synthetic-refresh-token")
	}
	encoded, _ := json.Marshal(document)
	return config.CredentialFiles{t.Provision.Auth: encoded}
}

// syntheticService is a device whose person chose every tool.
func syntheticService(t testing.TB, root string) *Service {
	t.Helper()
	service := &Service{Data: filepath.Join(root, "data"), Package: choicetest.Package(t, ""), Keychain: syntheticKeychain{}, Log: slog.New(slog.DiscardHandler)}
	choicetest.ChooseAll(t, service.Data, service.Package)
	return service
}

func TestEveryToolLendsOnlyItselfAndRewritesMountedFilesInPlace(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"codex", "grok"} {
		t.Run(name, func(t *testing.T) {
			tool, _ := Find(name)
			files := syntheticFiles(tool, time.Now())
			actual, _, err := tool.access(files)
			if err != nil {
				t.Fatal(err)
			}
			if candidate := strings.ReplaceAll(string(files[tool.Provision.Auth]), "synthetic-refresh-token", ""); len(tool.Provision.Broker.RefreshToken) > 0 {
				if _, _, err := tool.access(config.CredentialFiles{tool.Provision.Auth: []byte(candidate)}); err == nil {
					t.Fatal("accepted account credentials without their refresh token")
				}
			}
			service := syntheticService(t, t.TempDir())
			if err := service.seal(tool, files, nil); err != nil {
				t.Fatal(err)
			}
			loan, err := service.OpenLoan("workspace", tool, "en", environment.HubMachine, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(loan.Close)
			if _, _, err := loan.Begin(t.Context(), "workspace", "en", false); err != nil {
				t.Fatal(err)
			}
			name := tool.Provision.Auth
			if tool.Provision.Broker.StandInCommand != "" {
				name = "stand-in.json"
			}
			file := filepath.Join(loan.root, name)
			data, err := os.ReadFile(file)
			if err != nil || strings.Contains(string(data), actual) || strings.Contains(string(data), "synthetic-private") ||
				strings.Contains(string(data), "synthetic-refresh-token") || !strings.Contains(string(data), "guildbotics-stand-in-") {
				t.Fatalf("stand-in contract failed for %s", tool.Name)
			}
			before, err := os.Stat(file)
			if err != nil {
				t.Fatal(err)
			}
			loan.End()
			if _, _, err := loan.Begin(t.Context(), "workspace", "en", false); err != nil {
				t.Fatal(err)
			}
			after, err := os.Stat(file)
			if err != nil || !os.SameFile(before, after) || runtime.GOOS != "windows" && after.Mode().Perm()&0o077 != 0 {
				t.Fatalf("mounted stand-in was replaced or exposed: %v", err)
			}
			loan.End()
		})
	}
}

func TestParallelLoansSpendOneRefreshAndARejectedFreshLoginIsSticky(t *testing.T) {
	t.Parallel()
	for _, order := range []string{"parallel", "requester first", "requester last"} {
		t.Run(order, func(t *testing.T) {
			testRejectedFreshLogin(t, order)
		})
	}
}

func testRejectedFreshLogin(t *testing.T, order string) {
	tool, _ := Find("grok")
	service := syntheticService(t, t.TempDir())
	stale := accountFiles(tool, "expired-synthetic", time.Now().Add(-time.Minute))
	if err := service.seal(tool, stale, nil); err != nil {
		t.Fatal(err)
	}
	var rotations atomic.Int32
	service.Prepare = func(context.Context, string, string) (vm.Boot, Private, error) {
		return vm.Boot{}, func(_ context.Context, _ vm.Boot, _ vm.Process, _ map[string][]byte, capture []string, _ vm.Dialogue) (vm.PrivateSession, error) {
			rotations.Add(1)
			fresh := accountFiles(tool, "refreshed-synthetic", time.Now().Add(time.Hour))
			// The provider can rotate credentials and then exit with a failure.
			return vm.PrivateSession{Files: map[string][]byte{capture[0]: fresh[tool.Provision.Auth]}, Ended: vm.Ended{Code: 2}}, nil
		}, nil
	}
	answer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer refreshed-synthetic" {
			t.Error("the provider received an unexpected credential")
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(answer.Close)
	tool.Provision.Broker.Upstream = answer.URL
	first, err := service.OpenLoan("workspace", tool, "ja", environment.HubMachine, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(first.Close)
	second, err := service.OpenLoan("workspace", tool, "ja", environment.HubMachine, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(second.Close)
	loans := []*Loan{first, second}
	if order == "requester last" {
		loans = []*Loan{second, first}
	}
	begins := make(chan error, 2)
	for _, loan := range loans {
		begin := func() {
			_, _, err := loan.Begin(t.Context(), "workspace", "ja", false)
			begins <- err
		}
		if order == "parallel" {
			go begin()
		} else {
			begin()
		}
	}
	for range loans {
		if err := <-begins; err != nil {
			t.Fatal(err)
		}
	}
	if rotations.Load() != 1 {
		t.Fatalf("%d processes spent the refresh token", rotations.Load())
	}
	reject := func() int {
		t.Helper()
		reply, err := http.DefaultClient.Do(grokRequest(t, t.Context(), first))
		if err != nil {
			t.Fatal(err)
		}
		reply.Body.Close()
		return reply.StatusCode
	}
	status := reject()
	refused := first.End() != ""
	failed := service.Status(tool).AuthenticationFailed
	if status != 401 || !refused || !failed || rotations.Load() != 1 {
		t.Fatalf("status=%d refused=%t authenticationFailed=%t rotations=%d", status, refused, failed, rotations.Load())
	}
	second.End()
	// A later, independent turn can still refresh on its first rejection.
	if _, _, err := first.Begin(t.Context(), "workspace", "ja", false); err != nil {
		t.Fatal(err)
	}
	if status := reject(); status != 401 || rotations.Load() != 2 {
		t.Fatalf("independent turn: status=%d rotations=%d", status, rotations.Load())
	}
}

// grokRequest is a request of the turn that loan lends Grok's login.
func grokRequest(t *testing.T, ctx context.Context, loan *Loan) *http.Request {
	t.Helper()
	doc, err := os.ReadFile(filepath.Join(loan.root, "stand-in.json"))
	if err != nil {
		t.Fatal(err)
	}
	standIn, err := credentialDocument(doc)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(ctx, "GET", fmt.Sprintf("http://127.0.0.1:%d/v1/models", loan.Port()), nil)
	if err != nil {
		t.Fatal(err)
	}
	auth, _ := standIn["access_token"].(string)
	req.Header.Set("Authorization", "Bearer "+auth)
	return req
}

// The end of a turn cuts off the answer the provider is still giving.
func TestTheEndOfATurnStopsTheAnswerUnderWay(t *testing.T) {
	t.Parallel()
	tool, _ := Find("grok")
	service := syntheticService(t, t.TempDir())
	if err := service.seal(tool, syntheticFiles(tool, time.Now()), nil); err != nil {
		t.Fatal(err)
	}
	cancelled := make(chan struct{})
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "chunk")
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
		close(cancelled)
	}))
	t.Cleanup(provider.Close)
	tool.Provision.Broker.Upstream = provider.URL
	loan, err := service.OpenLoan("workspace", tool, "en", environment.HubMachine, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(loan.Close)
	if _, _, err := loan.Begin(t.Context(), "workspace", "en", false); err != nil {
		t.Fatal(err)
	}
	// An answer that outlives its turn fails here, not at the test's own limit.
	limited, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	answer, err := http.DefaultClient.Do(grokRequest(t, limited, loan))
	if err != nil {
		t.Fatal(err)
	}
	defer answer.Body.Close()
	first := make([]byte, 5)
	if _, err := io.ReadFull(answer.Body, first); err != nil || string(first) != "chunk" {
		t.Fatalf("first chunk: %q %v", first, err)
	}
	loan.End()
	if rest, err := io.ReadAll(answer.Body); err != nil || len(rest) != 0 {
		t.Errorf("the ended turn's answer: %q %v", rest, err)
	}
	<-cancelled
}

// A turn that begins while the login is being deleted takes no lock, and gets no
// credential once the deletion is done.
func TestATurnBegunDuringADeletionEndsWithIt(t *testing.T) {
	t.Parallel()
	tool, _ := Find("codex")
	service := syntheticService(t, t.TempDir())
	var loans []*Loan
	for range 3 {
		loan, err := service.OpenLoan("workspace", tool, "en", environment.HubMachine, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(loan.Close)
		loans = append(loans, loan)
	}
	for range 100 {
		if err := service.seal(tool, syntheticFiles(tool, time.Now()), []byte("one")); err != nil {
			t.Fatal(err)
		}
		var deleted atomic.Bool
		var turns sync.WaitGroup
		for _, loan := range loans {
			turns.Go(func() {
				for {
					if _, _, err := loan.Begin(t.Context(), "workspace", "en", false); err != nil || deleted.Load() {
						return
					}
					loan.End()
				}
			})
		}
		err := service.Delete(tool)
		deleted.Store(true)
		turns.Wait()
		if err != nil {
			t.Fatal(err)
		}
		for _, loan := range loans {
			loan.mu.Lock()
			token, _ := loan.access(t.Context(), "workspace", "en", "")
			loan.mu.Unlock()
			if token != "" {
				t.Fatal("a turn goes on with the deleted login")
			}
			loan.End()
		}
	}
}

// Withdrawing a choice, or deleting the saved login, ends a turn under way: its
// next request gets no credential, and none leaves the Hub. Logging in again
// does not bring back the login the turn began with.
func TestATurnUnderWayEndsWithItsChoiceOrItsLogin(t *testing.T) {
	t.Parallel()
	tool, _ := Find("codex")
	for name, c := range map[string]struct {
		end       func(*Service) error
		said      string
		nextBegin bool
	}{
		"choice withdrawn": {func(s *Service) error { return s.Choose(tool, environment.ChoiceRequest{}) },
			"Codex cannot be used because “Download” is not selected", false},
		"login deleted": {func(s *Service) error { return s.Delete(tool) },
			base.T("en", "intelligences.agent_environment.tool.login_changed", "tool", tool.Label), false},
		"login deleted and made again": {func(s *Service) error {
			return errors.Join(s.Delete(tool), s.seal(tool, syntheticFiles(tool, time.Now()), []byte("again")))
		}, base.T("en", "intelligences.agent_environment.tool.login_changed", "tool", tool.Label), true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service := syntheticService(t, t.TempDir())
			if err := service.seal(tool, syntheticFiles(tool, time.Now()), nil); err != nil {
				t.Fatal(err)
			}
			loan, err := service.OpenLoan("workspace", tool, "en", environment.HubMachine, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(loan.Close)
			if _, _, err := loan.Begin(t.Context(), "workspace", "en", false); err != nil {
				t.Fatal(err)
			}
			if err := c.end(service); err != nil {
				t.Fatal(err)
			}
			loan.mu.Lock()
			token, err := loan.access(t.Context(), "workspace", "en", "")
			loan.mu.Unlock()
			if _, refused := errors.AsType[host.LoginRefusal](err); token != "" || !refused || !strings.Contains(err.Error(), c.said) {
				t.Fatalf("lent %t, %v", token != "", err)
			}
			loan.End()
			if _, err := loan.Outcome(true); err != nil || strings.HasPrefix(name, "login deleted") && service.Status(tool).AuthenticationFailed {
				t.Fatalf("the ended turn marked a login: %v", err)
			}
			if _, _, err := loan.Begin(t.Context(), "workspace", "en", false); (err == nil) != c.nextBegin {
				t.Fatalf("the next turn: %v", err)
			}
		})
	}
}

// Work that did not say it uses the tool may run on any machine, but gets no
// login on one the tool was not chosen for.
func TestAMachineTheToolIsNotChosenForGetsNoLogin(t *testing.T) {
	t.Parallel()
	tool, _ := Find("codex")
	service := syntheticService(t, t.TempDir())
	if err := service.seal(tool, syntheticFiles(tool, time.Now()), nil); err != nil {
		t.Fatal(err)
	}
	loan, err := service.OpenLoan("workspace", tool, "en", "fixture-runner", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(loan.Close)
	if _, _, err := loan.Begin(t.Context(), "workspace", "en", false); err == nil || !strings.Contains(err.Error(), "Codex cannot be used because “Download” is not selected") {
		t.Fatal(err)
	}
}

func TestUsageSealsRotationBeforeFailureAndClearsMarkerOnlyForAValidReading(t *testing.T) {
	t.Parallel()
	tool, _ := Find("codex")
	service := syntheticService(t, t.TempDir())
	initial := syntheticFiles(tool, time.Now())
	if err := service.seal(tool, initial, nil); err != nil {
		t.Fatal(err)
	}
	if err := service.Outcome(tool, true); err != nil {
		t.Fatal(err)
	}
	next := accountFiles(tool, "next-synthetic", time.Now().Add(2*time.Hour))
	expected, _, _ := tool.access(next)
	phase := 0
	service.Prepare = func(context.Context, string, string) (vm.Boot, Private, error) {
		return vm.Boot{}, func(_ context.Context, boot vm.Boot, process vm.Process, given map[string][]byte, capture []string, d vm.Dialogue) (vm.PrivateSession, error) {
			if d.Interactive || boot.Network.Unrestricted || boot.Network.LocalNetwork || len(given) != 1 ||
				len(capture) != 1 || len(boot.Network.Domains) == 0 || process.Argv[len(process.Argv)-1] != tool.Name {
				t.Error("usage left its private credential plan")
			}
			files := map[string][]byte{capture[0]: append([]byte{}, next[tool.Provision.Auth]...)}
			switch phase {
			case 0:
				return vm.PrivateSession{Ended: vm.Ended{Code: 1}, Files: files}, nil
			case 1:
				return vm.PrivateSession{Ended: vm.Ended{Reply: []byte(`{"windows":[]}`)}, Files: files}, nil
			}
			return vm.PrivateSession{Ended: vm.Ended{Reply: []byte(`{"windows":[],"reset_credits":{"available_count":1}}`)}, Files: files}, nil
		}, nil
	}
	if _, err := service.Usage(t.Context(), "workspace", tool, "en"); err == nil {
		t.Fatal("failing provider exit reported usage")
	}
	stored, err := service.open(tool)
	if err != nil {
		t.Fatal(err)
	}
	got, _, err := tool.access(stored)
	if err != nil || got != expected || !service.Status(tool).AuthenticationFailed {
		t.Fatal("rotation or previous refusal was discarded")
	}
	phase = 1
	if _, err := service.Usage(t.Context(), "workspace", tool, "en"); err == nil || !service.Status(tool).AuthenticationFailed {
		t.Fatal("a missing reading cleared the refusal marker")
	}
	phase = 2
	if _, err := service.Usage(t.Context(), "workspace", tool, "en"); err != nil || service.Status(tool).AuthenticationFailed {
		t.Fatalf("reset credit did not count as a reading: %v", err)
	}
}

// A turn of Codex keeps the login it began with. It follows the renewals of
// that login, by itself, by another turn or by a reading of the usage, but
// never goes over to another login the person makes meanwhile, nor marks that
// one as refused.
func TestATurnNeverGoesOverToALoginMadeMeanwhile(t *testing.T) {
	t.Parallel()
	tool, _ := Find("codex")
	// Keep repeated logins identical and outside the five-minute refresh window.
	expiry := time.Now().Add(time.Hour)
	token := func(marker string) (config.CredentialFiles, string) {
		files := accountFiles(tool, marker, expiry)
		value, _, err := tool.access(files)
		if err != nil {
			t.Fatal(err)
		}
		return files, value
	}
	var accepted atomic.Value
	var sent []string
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		sent = append(sent, bearer[strings.LastIndex(bearer, ".")+1:])
		if bearer != accepted.Load() {
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	t.Cleanup(provider.Close)
	tool.Provision.Broker.Upstream = provider.URL
	service := syntheticService(t, t.TempDir())
	// The CLI leaves the next login, and says what it was started as.
	var next string
	var started []string
	service.Prepare = func(context.Context, string, string) (vm.Boot, Private, error) {
		return vm.Boot{}, func(_ context.Context, _ vm.Boot, process vm.Process, given map[string][]byte, capture []string, _ vm.Dialogue) (vm.PrivateSession, error) {
			started = append(started, strings.Join(process.Argv[max(0, len(process.Argv)-3):], " "))
			for _, data := range given {
				if _, expiry, err := tool.access(config.CredentialFiles{tool.Provision.Auth: data}); err != nil || strings.HasSuffix(started[len(started)-1], "models") && expiry.Unix() != 0 {
					t.Errorf("handed a login that Codex would not renew: %s %v", expiry, err)
				}
			}
			files, value := token(next)
			accepted.Store(value)
			return vm.PrivateSession{Files: map[string][]byte{capture[0]: files[tool.Provision.Auth]},
				Ended: vm.Ended{Reply: []byte(`{"windows":[{}]}`)}}, nil
		}, nil
	}
	login := func(marker string) {
		t.Helper()
		next = marker
		if err := service.Login(t.Context(), "workspace", tool, "en", vm.Dialogue{}); err != nil {
			t.Fatal(err)
		}
	}
	begin := func() (*Loan, func() (int, string)) {
		t.Helper()
		loan, err := service.OpenLoan("workspace", tool, "en", environment.HubMachine, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(loan.Close)
		env, _, err := loan.Begin(t.Context(), "workspace", "en", false)
		if err != nil {
			t.Fatal(err)
		}
		roots := x509.NewCertPool()
		roots.AppendCertsFromPEM(loan.gateway.CA)
		client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: "host.microsandbox.internal"}}}
		t.Cleanup(client.CloseIdleConnections)
		return loan, func() (int, string) {
			t.Helper()
			req, _ := http.NewRequestWithContext(t.Context(), "GET", fmt.Sprintf("https://127.0.0.1:%d/backend-api/codex/models", loan.Port()), nil)
			req.Header.Set("Authorization", "Bearer "+env["CODEX_CONNECTORS_TOKEN"])
			reply, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer reply.Body.Close()
			body, _ := io.ReadAll(reply.Body)
			return reply.StatusCode, string(body)
		}
	}

	login("first")
	one, askOne := begin()
	two, askTwo := begin()
	accepted.Store("")
	next = "first-renewed"
	if code, _ := askOne(); code != 200 {
		t.Fatalf("a renewed login was answered %d", code)
	}
	next = "first-read"
	if _, err := service.Usage(t.Context(), "workspace", tool, "en"); err != nil {
		t.Fatal(err)
	}
	if code, _ := askTwo(); code != 200 {
		t.Fatalf("a login renewed by others was answered %d", code)
	}
	two.End()
	three, askThree := begin()
	login("second")
	changed := base.T("en", "intelligences.agent_environment.tool.login_changed", "tool", tool.Label)
	for _, ask := range []func() (int, string){askThree, askOne} {
		if code, body := ask(); code != 401 || !strings.Contains(body, changed) {
			t.Errorf("a turn of the earlier login was answered %d %s", code, body)
		}
	}
	for _, loan := range []*Loan{one, three} {
		if changed, err := loan.Outcome(true); !changed || err != nil || service.Status(tool).AuthenticationFailed {
			t.Errorf("the refusal of the earlier login counts for the new one: %v", err)
		}
	}
	if reason := three.End(); reason != changed {
		t.Errorf("the turn ended with %q", reason)
	}
	_, askFour := begin()
	if code, _ := askFour(); code != 200 {
		t.Errorf("a turn of the new login was answered %d", code)
	}
	if want := []string{"first", "first-renewed", "first", "first-read", "first-read", "first-renewed", "second"}; !slices.Equal(sent, want) {
		t.Errorf("the provider got %q", sent)
	}
	if want := []string{"codex login --device-auth", "codex debug models", "-m guildbotics.guest.usage_probe codex", "codex login --device-auth"}; !slices.Equal(started, want) {
		t.Errorf("started %q", started)
	}
}

// signingInMeanwhile runs meanwhile once, while what is sealed is being read.
type signingInMeanwhile struct {
	syntheticKeychain
	meanwhile func()
}

func (k *signingInMeanwhile) Read() (string, bool, error) {
	if run := k.meanwhile; run != nil {
		k.meanwhile = nil
		run()
	}
	return k.syntheticKeychain.Read()
}

func TestTheOutcomeOfATurnNeverMarksALoginSavedAtThatMoment(t *testing.T) {
	t.Parallel()
	tool, _ := Find("codex")
	service := syntheticService(t, t.TempDir())
	keys := &signingInMeanwhile{}
	service.Keychain = keys
	service.Prepare = func(context.Context, string, string) (vm.Boot, Private, error) {
		return vm.Boot{}, func(_ context.Context, _ vm.Boot, _ vm.Process, _ map[string][]byte, capture []string, _ vm.Dialogue) (vm.PrivateSession, error) {
			return vm.PrivateSession{Files: map[string][]byte{capture[0]: syntheticFiles(tool, time.Now())[tool.Provision.Auth]}}, nil
		}, nil
	}
	login := func() error { return service.Login(t.Context(), "workspace", tool, "en", vm.Dialogue{}) }
	if err := login(); err != nil {
		t.Fatal(err)
	}
	loan, err := service.OpenLoan("workspace", tool, "en", environment.HubMachine, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(loan.Close)
	if _, _, err := loan.Begin(t.Context(), "workspace", "en", false); err != nil {
		t.Fatal(err)
	}
	saved := make(chan error, 1)
	keys.meanwhile = func() {
		file, _ := service.vault(tool)
		if held, err := config.HoldCredentials(file, 0); err == nil {
			held.Release()
			saved <- login()
			return
		}
		// The new login has to wait until the outcome is recorded.
		go func() { saved <- login() }()
	}
	_, outcome := loan.Outcome(true)
	if err := errors.Join(outcome, <-saved); err != nil || service.Status(tool).AuthenticationFailed {
		t.Errorf("the refusal of the earlier login counts for the new one: %v", err)
	}
}
