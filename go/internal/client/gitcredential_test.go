package client

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config/keychain"
)

func TestCachedTokenValidationDoesNotFollowRedirectsToAnotherOrigin(t *testing.T) {
	t.Parallel()
	var seen atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { seen.Add(1) }))
	defer target.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/api/v1/me", http.StatusTemporaryRedirect)
	}))
	defer source.Close()
	_, err := acquire(t.Context(), gitHTTP(), source.URL, t.TempDir(),
		func() (string, bool, error) { return "fixture-token", true, nil },
		func(string) error { t.Fatal("stored after a redirect"); return nil },
		func() (*base.GitCredential, error) { t.Fatal("issued after a redirect"); return nil, nil })
	if err == nil {
		t.Error("a redirected validation succeeded")
	}
	if seen.Load() != 0 {
		t.Error("the redirect was followed")
	}
}

func TestCachedTokensAreOriginScopedAndConcurrentMissesIssueOnce(t *testing.T) {
	t.Parallel()
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path != "/api/v1/me" || r.Header.Get("Authorization") != "Bearer fixture-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"name":"owner","kind":"owner"}`))
	}))
	defer server.Close()
	data := t.TempDir()
	var mu sync.Mutex
	cache := ""
	var issued atomic.Int32
	read := func() (string, bool, error) {
		mu.Lock()
		defer mu.Unlock()
		return cache, cache != "", nil
	}
	keep := func(token string) error {
		mu.Lock()
		defer mu.Unlock()
		cache = token
		return nil
	}
	issue := func() (*base.GitCredential, error) {
		issued.Add(1)
		credential := base.NewGitCredential("owner", "fixture-token")
		return &credential, nil
	}
	call := func() (*base.GitCredential, error) {
		return acquire(t.Context(), gitHTTP(), server.URL, data, read, keep, issue)
	}
	var wg sync.WaitGroup
	results := make([]*base.GitCredential, 2)
	for i := range results {
		wg.Go(func() {
			credential, err := call()
			if err != nil {
				t.Error(err)
			}
			results[i] = credential
		})
	}
	wg.Wait()
	if results[0] == nil || results[1] == nil || issued.Load() != 1 {
		t.Fatalf("%v, issued %d", results, issued.Load())
	}
	// An available cache needs neither the owner client nor device identity.
	if credential, err := acquire(t.Context(), gitHTTP(), server.URL, data, read, keep, func() (*base.GitCredential, error) {
		t.Fatal("issued on a cache hit")
		return nil, nil
	}); err != nil || credential == nil {
		t.Fatalf("cache hit: %v %v", credential, err)
	}
	mu.Lock()
	cache = "revoked"
	mu.Unlock()
	if credential, err := call(); err != nil || credential == nil || issued.Load() != 2 {
		t.Fatalf("after revocation: %v %v, issued %d", credential, err, issued.Load())
	}
	// Another origin has no cache entry; no token may be sent there.
	before := requests.Load()
	if credential, err := acquire(t.Context(), gitHTTP(), "http://127.0.0.1:1", data,
		func() (string, bool, error) { return "", false, nil }, keep,
		func() (*base.GitCredential, error) { return nil, nil }); err != nil || credential != nil {
		t.Fatalf("another origin: %v %v", credential, err)
	}
	if requests.Load() != before {
		t.Error("a token was sent for another origin")
	}
	if _, err := acquire(t.Context(), gitHTTP(), server.URL, data,
		func() (string, bool, error) { return "", false, keychain.ErrLocked }, keep,
		func() (*base.GitCredential, error) { t.Fatal("issued after a keychain failure"); return nil, nil }); err == nil {
		t.Error("a keychain failure was ignored")
	}
}

func readInput(t *testing.T, wire string) GitCredentialInput {
	t.Helper()
	input, err := ReadGitCredential(strings.NewReader(wire))
	if err != nil {
		t.Fatal(err)
	}
	return input
}

func TestCredentialPreflightUsesOnlyValidGetFieldsAndReplayDiscardsSecrets(t *testing.T) {
	t.Parallel()
	for _, wire := range []string{"host=localhost\n\n", "protocol=https\n\n", "protocol=http\nhost=user@localhost\n\n"} {
		input := readInput(t, wire)
		if input.NeedsHub("get") || input.Replay() != "\n" {
			t.Errorf("%q: %v %q", wire, input.NeedsHub("get"), input.Replay())
		}
	}
	input := readInput(t, "protocol=http\nhost=localhost:7878\npassword=fixture-secret\npath=repo\n\n")
	if !input.NeedsHub("get") {
		t.Error("a valid get needs no server")
	}
	for _, action := range []string{"store", "erase", "unknown"} {
		if input.NeedsHub(action) {
			t.Errorf("%s needs the server", action)
		}
	}
	replay := input.Replay()
	if replay != "protocol=http\nhost=localhost:7878\n\n" {
		t.Errorf("replay %q", replay)
	}
	if again := readInput(t, replay).Replay(); again != replay {
		t.Errorf("replayed again %q", again)
	}
	if crlf := readInput(t, "protocol=http\r\nhost=first\r\nhost=localhost:7878\r\n\r\n").Replay(); crlf != replay {
		t.Errorf("crlf %q", crlf)
	}
}

func TestGitHelperDistinguishesUnservedOriginFromMissingBackend(t *testing.T) {
	t.Parallel()
	const wire = "protocol=https\nhost=forge.example.invalid:9443\npath=a/b\npassword=fake-do-not-echo\n\n"
	for _, language := range []string{"en", "ja"} {
		for _, missingBackend := range []bool{false, true} {
			var stdout, stderr bytes.Buffer
			required := base.T(language, "cli.server.unreachable")
			if err := AnswerGitCredential("get", readInput(t, wire), &stdout, &stderr, language, func(origin string) (*base.GitCredential, error) {
				if origin != "https://forge.example.invalid:9443" {
					t.Errorf("origin %q", origin)
				}
				if missingBackend {
					return nil, errors.New(required)
				}
				return nil, nil
			}); err != nil {
				t.Fatal(err)
			}
			text := stderr.String()
			if missingBackend {
				if stdout.String() != "quit=1\n" || !strings.Contains(text, required) || strings.Contains(required, "cli.server.unreachable") {
					t.Errorf("%s missing backend: %q %q", language, stdout.String(), text)
				}
			} else if stdout.Len() != 0 || strings.TrimSpace(text) != base.T(language, "cli.git_credential.not_served", "origin", "https://forge.example.invalid:9443") {
				t.Errorf("%s unserved: %q %q", language, stdout.String(), text)
			}
			if strings.Contains(text, "fake-do-not-echo") || strings.Contains(text, "a/b") {
				t.Errorf("%s echoed the request: %q", language, text)
			}
		}
	}
}

func TestGitHelperEmitsCredentialsForTheOriginAndEndsTheSearchOnFailure(t *testing.T) {
	t.Parallel()
	const origin = "http://127.0.0.1:7878"
	for _, tc := range []struct {
		wire string
		fail bool
	}{
		{"capability[]=authtype\r\ncapability[]=state\r\nprotocol=http\r\nhost=127.0.0.1:7878\r\npath=git/acme/demo.git\r\nwwwauth[]=Basic realm=GuildBotics\r\n\r\n", false},
		{"protocol=http\nhost=127.0.0.1:7878", false},
		{"protocol=http\nhost=127.0.0.1:7878\n\n", true},
	} {
		var stdout, stderr bytes.Buffer
		if err := AnswerGitCredential("get", readInput(t, tc.wire), &stdout, &stderr, "en", func(asked string) (*base.GitCredential, error) {
			if asked != origin {
				t.Errorf("origin %q", asked)
			}
			if tc.fail {
				return nil, base.ServiceDiagnostic(base.ServiceUnavailable, "integrations.branvil.api.unreachable", map[string]string{"base_url": origin})
			}
			credential := base.NewGitCredential("otota", "bvt_fixture")
			return &credential, nil
		}); err != nil {
			t.Fatal(err)
		}
		if tc.fail {
			want := "The GuildBotics server is not reachable at " + origin + ". Check that GuildBotics is running on this machine.\n"
			if stdout.String() != "quit=1\n" || stderr.String() != want {
				t.Errorf("failure: %q %q", stdout.String(), stderr.String())
			}
		} else if stdout.String() != "username=otota\npassword=bvt_fixture\n" || stderr.Len() != 0 {
			t.Errorf("%q: %q %q", tc.wire, stdout.String(), stderr.String())
		}
	}
}

// helperEnvironment is a CLI's environment over home, in English, whose
// identity configuration is broken.
func helperEnvironment(t *testing.T) (Environment, string) {
	t.Helper()
	home := t.TempDir()
	identity := filepath.Join(home, "identity", ".guildbotics", "config")
	if err := os.MkdirAll(identity, 0o700); err != nil {
		t.Fatal(err)
	}
	// Neither the identity configuration nor the OS keychain is needed to
	// answer these requests.
	if err := os.WriteFile(filepath.Join(identity, "secrets.yml"), []byte("broken: ["), 0o600); err != nil {
		t.Fatal(err)
	}
	values := map[string]string{
		base.UserHomeEnv(): home, base.HomeEnv: filepath.Join(home, ".guildbotics"),
		base.IdentityRootEnv: filepath.Join(home, "identity"), "LANGUAGE": "en",
	}
	lookup := func(name string) (string, bool) { value, ok := values[name]; return value, ok }
	return Environment{Lookup: lookup, Cwd: home}, home
}

func TestGitCredentialProtocolIgnoresNonGetWithoutReadingIdentity(t *testing.T) {
	t.Parallel()
	env, home := helperEnvironment(t)
	const wire = "protocol=https\nhost=forge.example.invalid:9443\npath=a/b\npassword=fake-do-not-echo\n"
	for _, action := range []string{"store", "erase", "unknown"} {
		var stdout, stderr bytes.Buffer
		if err := RunGitCredential(t.Context(), action, readInput(t, wire), &stdout, &stderr, env, false); err != nil {
			t.Fatal(err)
		}
		if stdout.Len() != 0 || stderr.Len() != 0 {
			t.Errorf("%s: %q %q", action, stdout.String(), stderr.String())
		}
	}
	if _, err := os.Stat(filepath.Join(home, ".guildbotics")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the machine root was made: %v", err)
	}
}

func TestGitCredentialIgnoresInvalidOriginsWithoutReadingIdentityOrKeychain(t *testing.T) {
	t.Parallel()
	env, home := helperEnvironment(t)
	for _, request := range []string{
		"protocol=http\nhost=owner@127.0.0.1:7878\n",
		"protocol=https\nhost=forge.example.invalid/path\n",
		"protocol=http+unsafe\nhost=127.0.0.1:7878\n",
		"protocol=https\n",
		"host=127.0.0.1:7878\n",
		"host=127.0.0.1:7878\r\n",
	} {
		var stdout, stderr bytes.Buffer
		if err := RunGitCredential(t.Context(), "get", readInput(t, request+"password=fake-do-not-echo\n\n"), &stdout, &stderr, env, false); err != nil {
			t.Fatal(err)
		}
		if stdout.Len() != 0 || stderr.String() != "GuildBotics is connected to no service at  on this machine.\n" {
			t.Errorf("%q: %q %q", request, stdout.String(), stderr.String())
		}
	}
	if _, err := os.Stat(filepath.Join(home, ".guildbotics")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the machine root was made: %v", err)
	}
}
