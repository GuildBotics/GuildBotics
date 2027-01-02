package client

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"guildbotics/go/internal/base"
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
		if err := RunGitCredential(t.Context(), action, readInput(t, wire), &stdout, &stderr, env, nil); err != nil {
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
		if err := RunGitCredential(t.Context(), "get", readInput(t, request+"password=fake-do-not-echo\n\n"), &stdout, &stderr, env, nil); err != nil {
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
