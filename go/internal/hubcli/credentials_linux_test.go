package hubcli

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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
		cmd.Stdin = strings.NewReader("protocol=http\nhost=" + strings.TrimPrefix(server.URL, "http://") + "\n\n")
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
