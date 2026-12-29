package hubcli

import (
	"bytes"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/choicetest"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server"
	"guildbotics/go/internal/server/branvilvault"
	"guildbotics/go/internal/server/ops/toollogin"
	"guildbotics/go/internal/workspace"
)

func TestTransferStoppedHub(t *testing.T) {
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	join := filepath.Join
	mac := join(realTempDir(t), "Users", "test", "hub")
	linux := join(realTempDir(t), "home", "test", "hub")
	source := join(mac, "project")
	data := join(mac, "data")
	host := join(data, "code-host")
	archive := join(realTempDir(t), "transfer")
	port := freePort(t)
	t.Setenv(protocol.PortEnv, strconv.Itoa(port))
	t.Setenv("LANGUAGE", "en")
	a, b := &relocationKeys{}, &relocationKeys{}
	device := func(home string, k config.Keychain) config.DeviceKey {
		return config.DeviceKey{MachineRoot: home, Keychain: k}
	}
	must(device(mac, a).Ensure())
	must(device(linux, b).Ensure())
	const secret = "synthetic-transfer-fixture"
	run := func(home string, k config.Keychain, want int, args ...string) string {
		t.Helper()
		t.Setenv(base.HomeEnv, home)
		t.Setenv(base.IdentityRootEnv, join(home, "identity"))
		t.Setenv("GUILDBOTICS_CODE_HOST_DATA_DIR", join(home, "data", "code-host"))
		var out bytes.Buffer
		code := runCLI(append([]string{"server", "hub-data"}, args...), &out, &out, func(string, string) config.Keychain { return k })
		if strings.Contains(out.String(), secret) {
			t.Fatal("secret in output")
		}
		if code != want {
			t.Fatalf("%s returned %d: %s", args[0], code, out.String())
		}
		return strings.TrimSpace(out.String())
	}
	pubA := run(mac, a, 0, "transfer-key")
	pubB := run(linux, b, 0, "transfer-key")
	if pubA == pubB || len(pubA) != 64 {
		t.Fatal("expected distinct public keys")
	}
	must(workspace.WriteActive(data, source))
	choicetest.Choose(t, data, "", "codex")
	choices, err := os.ReadFile(join(data, environment.ChoicesFile))
	must(err)
	secrets := func(home, root string, k config.Keychain) *config.SecretStore {
		s, err := config.NewSecretStore(base.NewSharedWrites(join(home, "identity"), root), config.WorkspaceScope, device(home, k))
		must(err)
		return s
	}
	must(secrets(mac, source, a).Set("TEST_NAME", secret))
	vault := branvilvault.New(join(mac, "identity"), mac, a)
	names := branvil.NewSecrets(vault, host)
	must(vault.Set(names.Webhook(), secret))
	must(vault.Set(names.Account("owner", "github"), secret))
	tools, err := toollogin.Catalog()
	must(err)
	tool := tools[slices.IndexFunc(tools, func(tool toollogin.Tool) bool { return tool.Kept() })]
	// What a Hub of an earlier version kept of a login GuildBotics keeps no more.
	retired := func(home string) string { return join(home, "data", "agent_environment", "claude", "login.sealed") }
	must(config.SealCredentials(device(mac, a), retired(mac), "claude:default:claude-oauth", config.CredentialFiles{"auth": []byte(secret)}))
	// What the official Claude Code keeps on this machine stays here.
	for _, file := range []string{"claude-login.json", "volumes/gb-claude-fixture/.credentials.json"} {
		writeFixture(t, join(data, "msb", file), secret, 0600)
	}
	login := func(home string) string { return join(home, "data", "agent_environment", tool.Name, "login.sealed") }
	label := tool.Name + ":default:" + tool.Provision.Broker.Format
	must(config.SealCredentials(device(mac, a), login(mac), label, config.CredentialFiles{"auth": []byte(secret)}))
	cfg, err := branvil.LoadConfig("", host)
	must(err)
	git, err := exec.LookPath("git")
	must(err)
	url := "http://127.0.0.1:" + strconv.Itoa(port)
	svc, err := branvil.Open(t.Context(), cfg, vault, url, git)
	must(err)
	must(svc.RegisterExecutionRoot(source, "Example"))
	must(svc.Store.Write(func(w *store.Writer) error {
		var member branvil.Member
		key := store.Key{}.S("owner")
		if _, err := w.Get(store.Members, key, &member); err != nil {
			return err
		}
		member.Accounts = []branvil.Account{{Provider: "github", Kind: "token", Login: "fixture"}}
		return w.Put(store.Members, key, &member)
	}))
	must(svc.Close())
	writeFixture(t, join(host, "config.toml"), "[runner]\ndata_dir = '"+mac+"/work'\n", 0600)
	for _, file := range []string{"ci/logs/fixture.log", "ci/artifacts/fixture/file", "attachments/fixture"} {
		writeFixture(t, join(host, file), "history", 0600)
	}
	writeFixture(t, join(source, ".guildbotics", "local", "msb", "disk"), "excluded", 0600)
	export := func(code int) { t.Helper(); run(mac, a, code, "export", "--peer", pubB, "--to", archive) }
	load := func(code int) { t.Helper(); run(linux, b, code, "import", "--peer", pubA, "--from", archive) }
	lock, err := base.TryLock(join(data, protocol.LockFile))
	must(err)
	export(1)
	lock.Release()
	const member = ".guildbotics/config/team/members/mira/member.yml"
	const original = "is_active: true\nprofile: {roles: {writer: {}}}\n"
	writeFixture(t, join(source, member), original, 0600)
	export(0)
	data = join(linux, "data")
	lock, err = base.TryLock(join(data, protocol.LockFile))
	must(err)
	load(1)
	lock.Release()
	manifest := join(archive, "transfer.json")
	saved, err := os.ReadFile(manifest)
	must(err)
	must(os.WriteFile(manifest, append(saved, ' '), 0600))
	load(1)
	if _, err := os.Stat(join(linux, "identity")); !os.IsNotExist(err) {
		t.Fatal("installed unverified records")
	}
	must(os.WriteFile(manifest, saved, 0600))
	t.Setenv(protocol.PortEnv, strconv.Itoa(port-1))
	load(1)
	t.Setenv(protocol.PortEnv, strconv.Itoa(port))
	// A late conflict must not publish even the first part.
	must(os.MkdirAll(join(data, "code-host"), 0700))
	load(1)
	if _, err := os.Stat(join(linux, "identity")); !os.IsNotExist(err) {
		t.Fatal("partial install on conflict")
	}
	must(os.Remove(join(data, "code-host")))
	load(0)
	// Recreate an interruption just before the active workspace was installed.
	must(os.Rename(join(data, workspace.ActiveFile), join(linux, ".hub-import", "data", workspace.ActiveFile)))
	load(0)
	load(0)
	run(linux, b, 0, "check")
	if moved, err := os.ReadFile(join(data, environment.ChoicesFile)); err != nil || !bytes.Equal(moved, choices) {
		t.Fatalf("the tools chosen did not move: %v", err)
	}
	root, err := workspace.ReadActive(data)
	must(err)
	for path, want := range map[string]string{join(source, member): original, join(root, member): `{"is_active":true}`} {
		if data, err := os.ReadFile(path); err != nil || string(data) != want {
			t.Fatalf("unexpected member settings at %s: %v", path, err)
		}
	}
	if root != join(linux, "workspaces", "1") {
		t.Fatal(root)
	}
	if v, ok, err := secrets(linux, root, b).Get("TEST_NAME"); err != nil || !ok || v != secret {
		t.Fatal("workspace secret missing", err)
	}
	files, ok, err := config.UnsealCredentials(device(linux, b), login(linux), label)
	if err != nil || !ok || string(files["auth"]) != secret {
		t.Fatal("login missing", err)
	}
	for _, home := range []string{linux, archive} {
		must(filepath.WalkDir(home, func(path string, _ fs.DirEntry, err error) error {
			if strings.Contains(path, "claude") {
				t.Errorf("a login of Claude Code moved to %s", path)
			}
			return err
		}))
	}
	host = join(data, "code-host")
	for _, file := range []string{"ci/logs/fixture.log", "ci/artifacts/fixture/file", "attachments/fixture"} {
		raw, err := os.ReadFile(join(host, file))
		must(err)
		if string(raw) != "history" {
			t.Fatal(file)
		}
	}
	if _, err := os.Stat(join(root, ".guildbotics", "local", "msb")); !os.IsNotExist(err) {
		t.Fatal("copied VM")
	}
	vault = branvilvault.New(join(linux, "identity"), linux, b)
	names = branvil.NewSecrets(vault, host)
	for _, key := range []string{names.Webhook(), names.Account("owner", "github")} {
		if v, ok, err := vault.Get(key); err != nil || !ok || v != secret {
			t.Fatal("vault entry missing", err)
		}
	}
	for _, dir := range []string{archive, linux} {
		must(filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			raw, err := os.ReadFile(path)
			if bytes.Contains(raw, []byte(secret)) {
				t.Errorf("plaintext in %s", path)
			}
			if dir == linux && bytes.Contains(raw, []byte(mac)) {
				t.Errorf("stale root in %s", path)
			}
			return err
		}))
	}
	ready := make(chan bool, 1)
	hub, err := server.Start(server.Options{Data: data, IdentityRoot: join(linux, "identity"), Port: port, Keychain: b, Language: "en", CodeHost: server.Branvil(host, git, vault, nil, func(app *branvil.App) error {
		name, err := app.AgentWorkspace(root)
		ready <- err == nil && name == "Example" && app.BaseURL == url
		return err
	})})
	must(err)
	go func() {
		select {
		case ok := <-ready:
			if !ok {
				t.Error("workspace or base URL changed")
			}
		case <-t.Context().Done():
		}
		hub.Stop(true)
	}()
	held, err := hub.Serve()
	if held != nil {
		held.Release()
	}
	must(err)
}
