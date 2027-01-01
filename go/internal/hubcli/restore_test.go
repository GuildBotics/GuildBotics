package hubcli

import (
	"bytes"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/client"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/protocol"
	transfer "guildbotics/go/internal/protocol/backup"
	"guildbotics/go/internal/runner"
	"guildbotics/go/internal/server"
	"guildbotics/go/internal/server/branvilvault"
	"guildbotics/go/internal/server/ops/auth"
	"guildbotics/go/internal/workspace"
)

// A backup a backup machine received starts a Hub elsewhere: on the same
// machine its secrets follow the moved paths; on another, whose device key
// cannot open them, the restore names what to set again.
func TestRestoreReceivedBackupStartsAHubElsewhere(t *testing.T) {
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	join := filepath.Join
	tmp, err := base.Canonicalize(t.TempDir())
	must(err)
	port := freePort(t)
	t.Setenv(protocol.PortEnv, strconv.Itoa(port))
	t.Setenv("LANGUAGE", "en")
	git, err := exec.LookPath("git")
	must(err)
	const secret = "synthetic-restore-fixture"
	type machine struct {
		home, data, host, identity, project string
		keys                                config.Keychain
	}
	place := func(name string) machine {
		home := join(tmp, name)
		return machine{home, join(home, "data"), join(home, "data", "code-host"), join(home, "identity"), join(home, "project"), &relocationKeys{}}
	}
	settle := func(m machine) {
		t.Setenv(base.HomeEnv, m.home)
		t.Setenv(base.IdentityRootEnv, m.identity)
		t.Setenv("GUILDBOTICS_CODE_HOST_DATA_DIR", m.host)
	}
	// cli runs a command line in the environment settle chose for m.
	cli := func(m machine, args ...string) (string, int) {
		var out bytes.Buffer
		code := runCLI(args, &out, &out, func(string, string) config.Keychain { return m.keys })
		if strings.Contains(out.String(), secret) {
			return "secret in output", -1
		}
		return out.String(), code
	}
	run := func(m machine, want int, args ...string) string {
		t.Helper()
		settle(m)
		out, code := cli(m, args...)
		if code != want {
			t.Fatalf("%v returned %d: %s", args, code, out)
		}
		return out
	}
	// served runs a command line in serve's work, which cannot fail the test.
	served := func(m machine, args ...string) string {
		out, code := cli(m, args...)
		if code != 0 {
			panic(fmt.Sprint(args, " returned ", code, ": ", out))
		}
		return out
	}
	device := func(m machine) config.DeviceKey { return config.DeviceKey{MachineRoot: m.home, Keychain: m.keys} }
	vault := func(m machine) *branvilvault.Vault { return branvilvault.New(m.identity, m.home, m.keys) }
	workspaceSecrets := func(m machine) *config.SecretStore {
		s, err := config.NewSecretStore(base.NewSharedWrites(m.identity, m.project), config.WorkspaceScope, device(m))
		must(err)
		return s
	}
	// serve runs m's Hub until work, given its owner's API, returns.
	var codeHost *branvil.App // of the Hub serve runs
	serve := func(m machine, work func(api func(method, path string, body any) (int, map[string]any))) {
		t.Helper()
		settle(m)
		ready := make(chan *branvil.App, 1)
		hub, err := server.Start(server.Options{MachineName: "test-hub", Data: m.data, IdentityRoot: m.identity, Port: port, Keychain: m.keys, Language: "en",
			CodeHost: server.Branvil(m.host, git, vault(m), nil, func(app *branvil.App) error { ready <- app; return nil })})
		must(err)
		failure := make(chan any, 1)
		go func() {
			defer hub.Stop(true)
			defer func() { failure <- recover() }()
			codeHost = <-ready
			if name, err := codeHost.AgentWorkspace(m.project); err != nil || name != "Example" {
				panic(fmt.Sprintf("workspace %q: %v", name, err))
			}
			origin, token, err := client.LocalOwner(t.Context(), m.data, port, "en")
			if err != nil {
				panic(err)
			}
			api := func(method, path string, body any) (int, map[string]any) {
				raw, err := json.Marshal(body)
				if err != nil {
					panic(err)
				}
				req, err := http.NewRequestWithContext(t.Context(), method, origin+branvil.APIPrefix+path, bytes.NewReader(raw))
				if err != nil {
					panic(err)
				}
				req.Header.Set("Authorization", "Bearer "+token)
				req.Header.Set("Content-Type", "application/json")
				res, err := http.DefaultClient.Do(req)
				if err != nil {
					panic(err)
				}
				defer res.Body.Close()
				var view map[string]any
				_ = json.UnmarshalRead(res.Body, &view)
				return res.StatusCode, view
			}
			// ready runs before the code host's handler is installed.
			for code, _ := api("GET", "/repos", nil); code == http.StatusServiceUnavailable; code, _ = api("GET", "/repos", nil) {
				time.Sleep(10 * time.Millisecond)
			}
			work(api)
		}()
		held, err := hub.Serve()
		if held != nil {
			held.Release()
		}
		must(err)
		if failed := <-failure; failed != nil {
			t.Fatal(failed)
		}
	}

	// The Hub that is lost: a workspace and identity with secrets, a
	// repository with a ticket, and two connected machines.
	src := place("lost")
	must(device(src).Ensure())
	must(os.MkdirAll(src.project, 0o700))
	must(workspace.WriteActive(src.data, src.project))
	must(workspaceSecrets(src).Set("TEST_NAME", secret))
	names := branvil.NewSecrets(vault(src), src.host)
	must(vault(src).Set(names.Webhook(), secret))
	must(vault(src).Set(names.Account("owner", "github"), secret))
	cfg, err := branvil.LoadConfig("", src.host)
	must(err)
	svc, err := branvil.Open(t.Context(), cfg, vault(src), "http://127.0.0.1:"+strconv.Itoa(port), git)
	must(err)
	must(svc.RegisterExecutionRoot(src.project, "Example"))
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
	writeFixture(t, join(src.host, "config.toml"), "[runner]\ndata_dir = '"+src.home+"/work'\n", 0o600)
	registrations, err := auth.Open(src.data, port, time.Now)
	must(err)
	var ids []string
	for n := range 2 {
		key := base64.StdEncoding.EncodeToString([]byte("\x00\x00\x00\x0bssh-ed25519\x00\x00\x00\x20" + strings.Repeat(string(rune('a'+n)), 32)))
		code, _, err := registrations.Apply(key, "machine-"+strconv.Itoa(n))
		must(err)
		must(registrations.Decide(code, []auth.Role{auth.Runner}))
		id, _, _ := auth.KeyIdentity(key)
		ids = append(ids, id)
	}
	const linkEnv = "GUILDBOTICS_HUB_LINK_CI_ARTIFACTS"
	t.Setenv(linkEnv, "")
	artifact := join("ci", "artifacts", "attempt", "client.zip")
	live := join(src.host, artifact)
	payload := strings.Repeat("z", 1<<20)
	update := join(tmp, "update")
	transferStage := join(tmp, "transfer-stage")
	lightStage := join(tmp, "light-stage")
	archive := join(tmp, "taken")
	multi := join(tmp, "multi")
	second := join(src.home, "second")
	twin, twins := join(src.home, "Project"), join(tmp, "twins")
	writeFixture(t, join(second, ".guildbotics", "config", "marker"), "second", 0400)
	// Keep the repository accessible to chdir while the restored tag file
	// exceeds MAX_PATH. An empty repository never imports a bundle.
	tag := "refs/tags/" + strings.Repeat("v", 150)
	// Address the bare repository explicitly, as the Hub does. Only stdout
	// is an object ID. Keep Git diagnostics separate from the next command.
	repoGit := func(host string, args ...string) (string, error) {
		repo := branvil.Layout(host).RepoDir("Example/demo")
		cmd := runner.HubGitCommand(t.Context(), git, host, os.DevNull,
			append([]string{"--git-dir", base.GitPath(repo)}, args...),
			[]string{"GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid"})
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if args[0] == "hash-object" {
			cmd.Stdin = strings.NewReader("restore fixture\n")
		}
		out, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("git %s: %w: %s", args[0], err, stderr.String())
		}
		return strings.TrimSpace(string(out)), nil
	}
	var object string
	serve(src, func(api func(string, string, any) (int, map[string]any)) {
		if code, view := api("POST", "/repos", map[string]any{"path": "Example/demo"}); code != 201 {
			panic(fmt.Sprint("repository: ", code, view))
		}
		if code, view := api("POST", "/repos/Example%2Fdemo/tickets", map[string]any{"title": "Survives the restore"}); code != 201 {
			panic(fmt.Sprint("ticket: ", code, view))
		}
		blob, err := repoGit(src.host, "hash-object", "-w", "--stdin")
		if err != nil {
			panic(err)
		}
		object = blob
		if _, err := repoGit(src.host, "update-ref", tag, object); err != nil {
			panic(err)
		}
		served(src, "server", "hub-data", "backup", "--to", archive, "--without-ci-files")
		if err := workspace.Register(src.data, second); err != nil {
			panic(err)
		}
		if err := os.MkdirAll(filepath.Dir(live), 0700); err != nil {
			panic(err)
		}
		for path, body := range map[string]string{live: payload, live + ".part": "partial"} {
			if err := os.WriteFile(path, []byte(body), 0600); err != nil {
				panic(err)
			}
		}
		served(src, "server", "hub-data", "backup", "--to", multi)
		// Full transfers share completed ZIPs independently of the update environment.
		options, err := ServerOptions("en")
		if err != nil {
			panic(err)
		}
		if err := options.Backup(t.Context(), transferStage, false); err != nil {
			panic(err)
		}
		if err := options.Backup(t.Context(), lightStage, true); err != nil {
			panic(err)
		}
		t.Setenv(linkEnv, "1")
		served(src, "server", "hub-data", "backup", "--to", update)
		// An earlier version could register one directory in two cases on
		// Windows, each assigned to a workspace. Linux has two directories.
		if err := os.MkdirAll(join(twin, ".guildbotics"), 0o700); err != nil {
			panic(err)
		}
		if err := codeHost.RegisterExecutionRoot(twin, "Twin"); err != nil {
			panic(err)
		}
		registry, err := json.Marshal([]string{src.project, twin})
		if err != nil {
			panic(err)
		}
		if err := os.WriteFile(join(src.data, "workspaces.json"), registry, 0o600); err != nil {
			panic(err)
		}
		served(src, "server", "hub-data", "backup", "--to", twins)
	})
	t.Setenv(linkEnv, "")
	stat := func(path string) os.FileInfo {
		t.Helper()
		info, err := os.Stat(path)
		must(err)
		return info
	}
	zip := func(dir string) string { return join(dir, backupCodeHost, artifact) }
	for _, path := range []string{zip(lightStage), zip(lightStage) + ".part"} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("unexpected CI file in light backup %s: %v", path, err)
		}
	}
	// A pre-v7 backup must remain reusable for both rehearsal and live restore.
	const memberDir = ".guildbotics/config/team/members/mira"
	const oldIdentity = "person_id: mira\nname: Mira\nperson_type: agent\nspeaking_style: calm\nprofile: {character: {traits: [kind]}}\nrelationships: peers\n"
	const oldMember = "is_active: true\nprofile: {roles: {writer: {}}}\n"
	writeFixture(t, join(multi, "0", memberDir, "identity.yml"), oldIdentity, 0600)
	writeFixture(t, join(multi, "1", memberDir, "member.yml"), oldMember, 0600)
	const marker = ".guildbotics/state/schema.json"
	writeFixture(t, join(multi, "0", marker), `{"schema_version":6}`, 0600)
	checkMember := func(identity, project string) {
		t.Helper()
		for path, want := range map[string]string{
			join(multi, "0", marker):                    `{"schema_version":6}`,
			join(multi, "0", memberDir, "identity.yml"): oldIdentity,
			join(multi, "1", memberDir, "member.yml"):   oldMember,
			join(identity, memberDir, "identity.yml"):   `{"name":"Mira","person_id":"mira","person_type":"agent","speaking_style":"calm"}`,
			join(project, memberDir, "member.yml"):      `{"is_active":true}`,
		} {
			if data, err := os.ReadFile(path); err != nil || string(data) != want {
				t.Fatalf("unexpected member settings at %s: %v", path, err)
			}
		}
		raw, err := os.ReadFile(join(identity, marker))
		must(err)
		var version struct {
			Schema int `json:"schema_version"`
		}
		must(json.Unmarshal(raw, &version))
		if version.Schema <= 6 {
			t.Fatal("old build would accept restored member records")
		}
	}
	journal := join(tmp, "live-journal")
	t.Setenv("GUILDBOTICS_HUB_UPGRADE_JOURNAL", journal)
	manual := join(tmp, "manual")
	if out := run(src, 0, "server", "hub-data", "restore", "--from", multi, "--data-dir", manual); strings.Contains(out, "Add image") {
		t.Error("inspection copy prompted a change to the running Hub")
	}
	checkMember(join(manual, "0"), join(manual, "1"))
	if os.SameFile(stat(live), stat(zip(multi))) || os.SameFile(stat(zip(multi)), stat(zip(manual))) {
		t.Fatal("manual backup or restore shared a ZIP")
	}
	must(os.Chmod(zip(multi), 0400))
	before := stat(live)
	if before.Mode().Perm() != 0600 && !(runtime.GOOS == "windows" && before.Mode().Perm() == 0666) {
		t.Fatal("manual chmod reached the Hub")
	}
	must(os.Chmod(zip(multi), 0600))
	rehearsal := join(tmp, "rehearsal")
	run(src, 0, "server", "hub-data", "restore", "--from", update, "--data-dir", rehearsal, "--link-ci-artifacts")
	for _, action := range []string{"upgrade", "check"} {
		run(src, 0, "server", "hub-data", action, "--data-dir", rehearsal)
	}
	for _, dir := range []string{transferStage, update, rehearsal} {
		if !os.SameFile(before, stat(zip(dir))) || os.SameFile(stat(live+".part"), stat(zip(dir)+".part")) {
			t.Fatalf("wrong CI links in %s", dir)
		}
	}
	if got, err := os.ReadFile(live); err != nil || string(got) != payload || stat(live).Mode() != before.Mode() {
		t.Fatal("rehearsal changed the live ZIP", err)
	}
	must(os.Remove(zip(rehearsal)))
	must(os.Remove(live))
	run(src, 0, "server", "hub-data", "restore", "--from", update, "--data-dir", join(tmp, "retry"), "--link-ci-artifacts")
	// The backup machine receives it as a light backup.
	var stream bytes.Buffer
	must(transfer.Send(&stream, archive))
	received := join(tmp, "backup-machine")
	must(transfer.Receive(&stream, received, "light", 1))
	copies, err := os.ReadDir(join(received, "guildbotics-light"))
	if err != nil || len(copies) != 1 {
		t.Fatal(copies, err)
	}
	generation := join(received, "guildbotics-light", copies[0].Name())

	// The same machine, another place: the device key opens the secrets,
	// named after the old code host directory.
	moved := place("moved")
	if runtime.GOOS == "windows" {
		// A short staging name must not hide an unusable final location.
		tooDeep := join(tmp, strings.Repeat("x", 220))
		if out := run(src, 1, "server", "hub-data", "restore", "--from", multi, "--data-dir", tooDeep); !strings.Contains(out, "chdir") {
			t.Fatal(out)
		}
		moved = place(strings.Repeat("a", max(1, 135-len(utf16.Encode([]rune(base.GitPath(tmp)))))))
		tagPath := join(branvil.Layout(moved.host).RepoDir("Example/demo"), tag)
		if len(utf16.Encode([]rune(base.GitPath(tagPath)))) <= 260 {
			t.Fatal("restored tag path must exceed MAX_PATH")
		}
	}
	moved.keys = src.keys
	if out := run(moved, 1, "server", "hub-data", "restore", "--from", generation,
		"--workspace", src.project+"="+moved.project); !strings.Contains(out, "--from-code-host") {
		t.Fatal(out)
	}
	if out := run(moved, 1, "server", "hub-data", "restore", "--from", multi, "--link-ci-artifacts"); !strings.Contains(out, "--data-dir") {
		t.Fatal(out)
	}
	t.Setenv("LANGUAGE", "ja")
	out := run(moved, 0, "server", "hub-data", "restore", "--from", multi,
		"--from-code-host", src.host, "--workspace", src.project+"="+moved.project,
		"--workspace", second+"="+join(moved.home, "second"))
	t.Setenv("LANGUAGE", "en")
	checkMember(moved.identity, moved.project)
	if !strings.Contains(out, ".guildbotics-ci.toml") || !strings.Contains(out, "設定 → エージェント実行環境 → イメージ → イメージを追加") {
		t.Error("restore with readable secrets did not explain how to register CI images")
	}
	if got, err := repoGit(moved.host, "rev-parse", tag); err != nil || got != object {
		t.Fatalf("restored tag: got %q, want %q: %v", got, object, err)
	}
	if _, err := os.Stat(journal); !os.IsNotExist(err) {
		t.Fatal("restore used the live upgrade journal", err)
	}
	must(os.WriteFile(zip(multi), []byte("changed"), 0600))
	if got, err := os.ReadFile(join(moved.host, artifact)); err != nil || string(got) != payload {
		t.Fatal("live restore shares the archive", err)
	}
	if got, err := os.ReadFile(join(moved.home, "second", ".guildbotics", "config", "marker")); err != nil || string(got) != "second" {
		t.Fatal("second workspace was not restored", err)
	}
	if strings.Contains(out, "TEST_NAME") || strings.Contains(out, "owner の github") {
		t.Fatalf("readable secrets reported as lost: %s", out)
	}
	if v, ok, err := workspaceSecrets(moved).Get("TEST_NAME"); err != nil || !ok || v != secret {
		t.Fatal("workspace secret did not follow", err)
	}
	names = branvil.NewSecrets(vault(moved), moved.host)
	for _, key := range []string{names.Webhook(), names.Account("owner", "github")} {
		if v, ok, err := vault(moved).Get(key); err != nil || !ok || v != secret {
			t.Fatal("upstream secret did not follow the code host", err)
		}
	}

	// Both cases of a directory are restored, each to a place of its own.
	split := place("split")
	split.keys = src.keys
	apart := func(to string) []string {
		return []string{"server", "hub-data", "restore", "--from", twins, "--from-code-host", src.host,
			"--workspace", src.project + "=" + split.project, "--workspace", twin + "=" + to}
	}
	if out := run(split, 1, apart(split.project)...); !strings.Contains(out, "--workspace OLD=NEW") || !strings.Contains(out, twin) {
		t.Fatal(out)
	}
	run(split, 0, apart(join(split.home, "twin"))...)
	serve(split, func(func(string, string, any) (int, map[string]any)) {
		if name, err := codeHost.AgentWorkspace(join(split.home, "twin")); err != nil || name != "Twin" {
			panic(fmt.Sprintf("second case assigned to %q: %v", name, err))
		}
	})

	// Another machine: its device key cannot open them. Without a key
	// (Linux before hub-credentials) nothing is restored.
	other := place("other")
	other.keys = unprovisionedKeys{}
	restore := []string{"server", "hub-data", "restore", "--from", generation, "--workspace", src.project + "=" + other.project}
	if out := run(other, 1, restore...); !strings.Contains(out, "hub-credentials") {
		t.Fatal(out)
	}
	if _, err := os.Stat(other.identity); !os.IsNotExist(err) {
		t.Fatal("restored without a device key", err)
	}
	other.keys = &relocationKeys{}
	// An empty --data-dir, as from an unset variable, does not restore into
	// the Hub; nor does a workspace inside the code host directory. Neither
	// leaves anything that stops the corrected retry below.
	if out := run(other, 1, append(slices.Clone(restore), "--data-dir=")...); strings.Contains(out, "restored into") {
		t.Fatal(out)
	}
	nested := []string{"server", "hub-data", "restore", "--from", generation, "--workspace", src.project + "=" + join(other.host, "project")}
	if out := run(other, 1, nested...); !strings.Contains(out, "must not lie inside one another") {
		t.Fatal(out)
	}
	if _, err := os.Stat(join(other.host, "project")); !os.IsNotExist(err) {
		t.Fatal("wrote into the code host before refusing", err)
	}
	// A failure after the first record moves puts every part back.
	registry := join(other.data, "workspaces.json")
	must(os.WriteFile(registry, []byte("{"), 0o600))
	run(other, 1, restore...)
	for _, left := range []string{join(other.identity, ".guildbotics"), join(other.project, ".guildbotics"), join(other.host, "config.toml")} {
		if _, err := os.Stat(left); !os.IsNotExist(err) {
			t.Fatal("left after a failed restore:", left, err)
		}
	}
	if entries, _ := os.ReadDir(join(other.data, "server")); len(entries) != 0 {
		t.Fatal("machine registrations left after a failed restore")
	}
	must(os.Remove(registry))
	// The put-back forgets only what this restore registered.
	active := join(other.data, workspace.ActiveFile)
	must(os.Mkdir(active, 0o700))
	run(other, 1, restore...)
	if roots, err := workspace.Registered(other.data); err != nil || len(roots) != 0 {
		t.Fatal("registration left after a failed restore", roots, err)
	}
	must(workspace.Register(other.data, other.project))
	run(other, 1, restore...)
	if roots, err := workspace.Registered(other.data); err != nil || !slices.Equal(roots, []string{other.project}) {
		t.Fatal("registration made before the restore was lost", roots, err)
	}
	must(os.Remove(active))
	out = run(other, 0, restore...)
	for _, want := range []string{"Set TEST_NAME again: guildbotics secrets --workspace " + other.project + " set TEST_NAME",
		"Set the github account of owner again", "Set the webhook URL again", "guildbotics environment login", "guildbotics machine resume",
		".guildbotics-ci.toml", "Settings → Agent execution environment → Images → Add image"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q: %s", want, out)
		}
	}
	if _, ok, err := workspaceSecrets(other).Get("TEST_NAME"); err != nil || ok {
		t.Fatal("unreadable store kept", err)
	}
	must(workspaceSecrets(other).Set("TEST_NAME", secret))
	if raw, err := os.ReadFile(join(other.host, "config.toml")); err != nil || strings.Contains(string(raw), src.home) {
		t.Fatalf("CI work directory of the lost machine: %s %v", raw, err)
	}
	// A second restore must not mix with the restored Hub.
	if out := run(other, 1, restore...); !strings.Contains(out, "already has records") {
		t.Fatal(out)
	}
	if root, err := workspace.ReadActive(other.data); err != nil || root != other.project {
		t.Fatal("selected workspace", root, err)
	}
	serve(other, func(api func(string, string, any) (int, map[string]any)) {
		if code, view := api("GET", "/repos/Example%2Fdemo", nil); code != 200 || view["path"] != "example/demo" && view["path"] != "Example/demo" {
			panic(fmt.Sprint("repository: ", code, view))
		}
		if code, view := api("GET", "/repos/Example%2Fdemo/tickets/1", nil); code != 200 || view["title"] != "Survives the restore" {
			panic(fmt.Sprint("ticket: ", code, view))
		}
		listed := served(other, "machine", "list")
		if strings.Count(listed, "Backup taken at") != 2 {
			panic("machines not paused: " + listed)
		}
		served(other, "machine", "resume", ids[0])
		served(other, "machine", "disconnect", ids[1])
		listed = served(other, "machine", "list")
		if strings.Contains(listed, "Backup taken at") || !strings.Contains(listed, ids[0]) || strings.Contains(listed, ids[1]) {
			panic("machine states: " + listed)
		}
	})
}

// unprovisionedKeys is a keychain the CLI cannot add the device key to, as
// a Linux Hub's before server hub-credentials.
type unprovisionedKeys struct{}

func (unprovisionedKeys) Read() (string, bool, error) { return "", false, nil }
func (unprovisionedKeys) Create(string) error         { return errors.New("credential missing") }
