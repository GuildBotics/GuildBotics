package hubcli

import (
	"bytes"
	"encoding/base64"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/config/keychain"
	"guildbotics/go/internal/server/branvilvault"
)

func TestLinuxHubCredentials(t *testing.T) {
	root := t.TempDir()
	identity := filepath.Join(root, "identity")
	t.Setenv(base.HomeEnv, root)
	t.Setenv(base.IdentityRootEnv, identity)
	t.Setenv("CREDENTIALS_DIRECTORY", "")
	t.Setenv("PATH", root+":/usr/bin:/bin")
	writeFixture(t, filepath.Join(root, "systemd-creds"), fakeCreds, 0700)
	for range 2 {
		if err := installCredentials("en"); err != nil {
			t.Fatal(err)
		}
		options, err := ServerOptions("en")
		if err != nil {
			t.Fatal(err)
		}
		vault := branvilvault.New(identity, root, options.Keychain)
		if _, found, err := vault.Get("fixture"); err != nil {
			t.Fatal(err)
		} else if !found {
			if err := vault.Set("fixture", "test"); err != nil {
				t.Fatal(err)
			}
		}
	}
	key, found, err := hubKey(root, "en").Read()
	if err != nil || !found {
		t.Fatal("device key unavailable")
	}
	dir := t.TempDir()
	writeFixture(t, filepath.Join(dir, keychain.Device), key, 0400)
	writeFixture(t, filepath.Join(dir, keychain.Git), "{}", 0600)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture" {
			w.WriteHeader(401)
			return
		}
		w.Write([]byte(`{"kind":"owner","name":"test"}`))
	}))
	defer server.Close()
	git := deviceCredential(root, "en")
	git.Name = keychain.Git
	if err := git.SaveGitTokens(map[string]string{server.URL: "fixture"}); err != nil {
		t.Fatal(err)
	}
	env := cliTestEnv(t).With(base.HomeEnv, root, base.IdentityRootEnv, identity, "PATH", os.Getenv("PATH"), "LANGUAGE", "en")
	check := func(env basetest.Env) {
		cmd := basetest.Command(t, "guildbotics", env, "git-credential", "get")
		cmd.Stdin = strings.NewReader("protocol=http\nhost=" + strings.TrimPrefix(server.URL, "http://"))
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if out, err := cmd.Output(); err != nil || !bytes.Contains(out, []byte("password=fixture\n")) {
			t.Fatal("Git helper did not use the stored credential", err, stderr.String())
		}
	}
	check(env)
	check(env.With("CREDENTIALS_DIRECTORY", dir))
	raw, err := os.ReadFile(filepath.Join(root, "hub", keychain.Git+".cred"))
	if err != nil || bytes.Contains(raw, []byte("fixture")) {
		t.Fatal("Git credential storage", err)
	}
	writeFixture(t, filepath.Join(dir, keychain.Git), `{"`+server.URL+`":"fixture"}`, 0400)
	check(env.With("CREDENTIALS_DIRECTORY", dir, "PATH", root+"/empty"))
	t.Setenv("CREDENTIALS_DIRECTORY", dir)
	t.Setenv("PATH", root+"/empty")
	vault := branvilvault.New(identity, root, hubKey(root, "en"))
	if value, ok, err := vault.Get("fixture"); err != nil || !ok || value != "test" {
		t.Fatal("unit could not open SSH credentials", err)
	}
	store, err := config.NewSecretStore(base.NewSharedWrites(identity, ""), config.IdentityScope, config.DeviceKey{MachineRoot: root, Keychain: hubKey(root, "en")})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set(legacyAdminToken, "obsolete"); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"server", "hub-notify", "--key", "fixture"}, {"server", "windows-release-key"}, {"server", "hub-data", "upgrade"}, {"secrets", "--identities", "list"}} {
		if out, err := basetest.Command(t, "guildbotics", env.With("CREDENTIALS_DIRECTORY", dir, "PATH", root+"/empty"), args...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", args, out)
		}
	}
	if _, found, err := store.Get(legacyAdminToken); err != nil || found {
		t.Fatal("upgrade did not remove the old credential", err)
	}
}

func TestLinuxHubCredentialErrors(t *testing.T) {
	for _, lang := range []string{"en", "ja"} {
		root := t.TempDir()
		env := cliTestEnv(t).With(base.HomeEnv, root, "PATH", root, "LANGUAGE", lang)
		check := func(reason string) {
			out, err := basetest.Command(t, "guildbotics", env, "secrets", "--identities", "status").CombinedOutput()
			want := base.T(lang, "cli.server.hub_credential_"+reason, "name", keychain.Device)
			if err == nil || !strings.Contains(string(out), want) || !strings.Contains(want, keychain.Device) || bytes.Contains(out, []byte("sensitive")) {
				t.Fatalf("%s %s: %s", lang, reason, out)
			}
		}
		check("missing")
		writeFixture(t, filepath.Join(root, "hub", keychain.Device+".cred"), "invalid", 0600)
		check("unsupported")
		writeFixture(t, filepath.Join(root, "systemd-creds"), "#!/bin/sh\n[ \"$2\" = --version ] && exit 0\necho sensitive >&2\nexit 1\n", 0700)
		check("decrypt")
	}
}

func gitHelperPeer(t *testing.T, origin, cache, reply string, requests *atomic.Int32) (cliPeer, basetest.Env) {
	t.Helper()
	peer := newCLIPeer(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Origin string `json:"origin"`
		}
		if r.Method != "POST" || r.URL.Path != "/git-credentials" || json.UnmarshalRead(r.Body, &req) != nil || req.Origin != origin {
			t.Error("invalid issuance request")
		}
		requests.Add(1)
		w.Write([]byte(reply))
	})

	root := filepath.Dir(peer.data)
	writeFixture(t, filepath.Join(root, "systemd-creds"), fakeCreds, 0700)
	writeFixture(t, filepath.Join(root, "hub", keychain.Git+".cred"), base64.StdEncoding.EncodeToString([]byte(cache)), 0600)
	return peer, peer.env.With("PATH", root+":/usr/bin:/bin")
}

func checkGitGet(t *testing.T, env basetest.Env, origin, answer, message string) {
	t.Helper()
	cmd := basetest.Command(t, "guildbotics", env, "git-credential", "get")
	cmd.Stdin = strings.NewReader("capability[]=authtype\r\nprotocol=http\r\nhost=" + strings.TrimPrefix(origin, "http://") + "\r\npath=a/b\r\npassword=fake-do-not-echo\r\n\r\n")
	var diag bytes.Buffer
	cmd.Stderr = &diag
	out, err := cmd.Output()
	if err != nil || string(out) != answer || diag.String() != message {
		t.Errorf("git-credential get for %s: exit %v, expected reply %t, expected diagnostic %t", origin, err, string(out) == answer, diag.String() == message)
	}
}

func TestGitGetRefreshesARevokedCredentialOnce(t *testing.T) {
	t.Parallel()
	var unavailable atomic.Bool
	var revoked, issued atomic.Int32
	both := make(chan struct{})
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if unavailable.Load() {
			panic(http.ErrAbortHandler)
		}
		if r.URL.Path != "/api/v1/me" {
			t.Error("unexpected validation path")
		}
		switch r.Header.Get("Authorization") {
		case "Bearer stale":
			// Both processes must see the revoked credential before either can renew it.
			if revoked.Add(1) == 2 {
				close(both)
			}
			select {
			case <-both:
			case <-r.Context().Done():
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
		case "Bearer replacement":
			w.Write([]byte(`{"name":"owner","kind":"owner"}`))
		default:
			t.Error("unexpected credential")
		}
	}))
	defer host.Close()
	peer, env := gitHelperPeer(t, host.URL, `{"`+host.URL+`":"stale"}`, `{"username":"owner","password":"replacement"}`, &issued)
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() { checkGitGet(t, env, host.URL, "username=owner\npassword=replacement\n", "") })
	}
	wg.Wait()
	if issued.Load() != 1 || revoked.Load() < 2 {
		t.Fatalf("issued %d times after %d revoked requests", issued.Load(), revoked.Load())
	}
	peer.release()
	checkGitGet(t, env, host.URL, "username=owner\npassword=replacement\n", "")
	unavailable.Store(true)
	checkGitGet(t, env, host.URL, "quit=1\n", "The GuildBotics server is not reachable at "+host.URL+". Check that GuildBotics is running on this machine.\n")
}

func TestGitGetOnlyContinuesForAnUnservedOrigin(t *testing.T) {
	t.Parallel()
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("credential sent to another origin") }))
	defer other.Close()
	var requests atomic.Int32
	peer, env := gitHelperPeer(t, other.URL, `{"http://127.0.0.1:1":"unrelated"}`, "null", &requests)
	for _, language := range []string{"en", "ja"} {
		checkGitGet(t, env.With("LANGUAGE", language), other.URL, "", base.T(language, "cli.git_credential.not_served", "origin", other.URL)+"\n")
	}
	checkGitGet(t, env.With("CREDENTIALS_DIRECTORY", t.TempDir()), other.URL, "quit=1\n", "GuildBotics could not hand git this machine's code host token: Hub credential guildbotics-git is missing or unreadable.\n")
	if requests.Load() != 2 {
		t.Fatalf("unexpected issuance attempts: %d", requests.Load())
	}
	peer.release()
	for _, language := range []string{"en", "ja"} {
		checkGitGet(t, env.With("LANGUAGE", language), other.URL, "quit=1\n", base.T(language, "integrations.branvil.owner_git.unavailable", "reason", base.T(language, "cli.server.unreachable"))+"\n")
	}
}
