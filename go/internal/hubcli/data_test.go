package hubcli

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/config"
	transfer "guildbotics/go/internal/protocol/backup"
	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/workspace"
)

func refuseNonempty(t *testing.T, env basetest.Env, args ...string) {
	t.Helper()
	dest := t.TempDir()
	marker := filepath.Join(dest, "marker")
	writeFixture(t, marker, "keep", 0o600)
	out, err := basetest.Command(t, "guildbotics", env, append([]string{"server", "hub-data"}, append(args, dest)...)...).CombinedOutput()
	if err == nil || !strings.Contains(string(out), "destination must be empty") {
		t.Fatalf("%v: %s %v", args, out, err)
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "keep" {
		t.Fatal("changed destination", err)
	}
}

func TestHubDataRestoresAnActualRustBackupAndMigratesOnlyCopiedRoots(t *testing.T) {
	t.Parallel()
	env := cliTestEnv(t).With("LANGUAGE", "en")
	archive := filepath.Join(env.Home, "archive")
	identity := filepath.Join(env.Home, "live identity")
	workspace := filepath.Join(env.Home, "live workspace")
	result := ".guildbotics/state/task-runs/fixture/result.json"
	const old = "http://127.0.0.1:7878/acme/demo/-/tickets/7?tab=activity#reply"
	const updated = "http://127.0.0.1:7878/workspaces/acme/repos/demo/tickets/7?tab=activity#reply"
	const other = "https://example.test/acme/demo/-/tickets/7"
	run := `{"run_id":"fixture","work_kind":"ticket","execution_mode":"autonomous","member_id":"alex","device_id":"fixture","started_at":"2026-12-01T00:00:00Z",` +
		`"work_identity":{"ticket_url":"` + old + `"},"attributes":{"target.url":"` + old +
		`","other_url":"` + old + `","other_output":"` + old + `"},"result":{"subject_type":"ticket","subject_id":"7","status":"done","subject_url":"` + old +
		`"},"provider_evidence":[{"payload":{"target":{"url":"` + old + `","id":"` + other + `"}}}]}`
	writeFixture(t, filepath.Join(workspace, result), run, 0o600)
	writeFixture(t, filepath.Join(identity, ".guildbotics/state/schema.json"), `{"schema_version":999}`, 0o600)
	writeFixture(t, filepath.Join(archive, "0", ".guildbotics/state/schema.json"), `{"schema_version":4}`, 0o600)
	writeFixture(t, filepath.Join(archive, "1", result), run, 0o600)
	checkout := ".guildbotics/local/member_git/fixture/checkouts/preserved.json"
	legacyCheckout := `{"repository":"fixture/demo","owner":"fixture","branch":"ticket/12"}`
	writeFixture(t, filepath.Join(archive, "1", checkout), legacyCheckout, 0o600)
	project := "services:\n  ticket_service: {name: Branvil, workspace: Fixture}\n  code_hosting_service: {name: branvil, workspace: fixture}\n"
	writeFixture(t, filepath.Join(archive, "1", workspaceProject), project, 0o600)
	if err := writeBackupManifest(archive, []string{identity, workspace}); err != nil {
		t.Fatal(err)
	}
	fixture := filepath.Join("..", "branvil", "testdata", "schema-58", "backup")
	if err := os.CopyFS(filepath.Join(archive, backupCodeHost), os.DirFS(fixture)); err != nil {
		t.Fatal(err)
	}
	var stream bytes.Buffer
	if err := transfer.Send(&stream, archive); err != nil {
		t.Fatal(err)
	}
	if err := transfer.Receive(&stream, env.Home, "full", 1); err != nil {
		t.Fatal(err)
	}
	copies, err := os.ReadDir(filepath.Join(env.Home, "guildbotics-full"))
	if err != nil || len(copies) != 1 {
		t.Fatal(err)
	}
	archive = filepath.Join(env.Home, "guildbotics-full", copies[0].Name())
	target := filepath.Join(env.Home, "rehearsal")
	runCLI := func(args ...string) string {
		t.Helper()
		cmd := basetest.Command(t, "guildbotics", env, append([]string{"server", "hub-data"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	refuseNonempty(t, env, "restore", "--from", archive, "--data-dir")
	out := runCLI("restore", "--from", archive, "--data-dir", target)
	if !strings.Contains(out, "upgraded the backup from schema version 58 to 62") {
		t.Fatalf("missing the Branvil conversion: %s", out)
	}
	runCLI("check", "--data-dir", target)
	index := filepath.Join(target, "1", ".guildbotics/local/cache/task-runs/index.jsonl")
	writeFixture(t, index, "old run URL "+old, 0o600)
	runCLI("upgrade", "--data-dir", target)
	if _, err := os.Stat(index); !os.IsNotExist(err) {
		t.Fatalf("stale run index survived upgrade: %v", err)
	}
	runCLI("reindex", "--data-dir", target)
	for path, want := range map[string]string{filepath.Join(workspace, result): run,
		filepath.Join(archive, "1", result): run, filepath.Join(archive, "1", checkout): legacyCheckout, filepath.Join(identity, ".guildbotics/state/schema.json"): `{"schema_version":999}`} {
		raw, err := os.ReadFile(path)
		if err != nil || string(raw) != want {
			t.Errorf("modified source %s: %q, %v", path, raw, err)
		}
	}
	raw, err := os.ReadFile(filepath.Join(target, "1", result))
	if err != nil || strings.Count(string(raw), updated) != 4 || strings.Count(string(raw), old) != 2 || !bytes.Contains(raw, []byte(other)) {
		t.Fatalf("structured links were not migrated: %s, %v", raw, err)
	}
	raw, err = os.ReadFile(filepath.Join(target, "1", workspaceProject))
	if err != nil || bytes.Contains(raw, []byte("workspace")) {
		t.Fatalf("legacy scopes remain: %s, %v", raw, err)
	}
	db, err := store.Open(branvil.Layout(filepath.Join(target, backupCodeHost)).DB(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	app := branvil.App{Store: db}
	if root, err := app.ExecutionRoot("fixture"); err != nil || root != workspace {
		t.Errorf("execution root = %q, %v", root, err)
	}
}

func TestHubDataChecksEveryRecordAndValidatesAllRootsBeforeUpgrading(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, sample, failure string }{
		{"bad.json", `{"schema_version":0}`, "unsupported record schema"},
		{"bad.yml", "schema_version: 999\n", "unsupported record schema"},
		{"bad.jsonl", `{"schema_version":4}` + "\n" + `{"schema_version":999}` + "\n", "line 2: unsupported record schema"},
		{"torn.jsonl", "{}\ntorn row\n", "line 2:"},
		{"bad.yaml", "a: [\n", "Invalid YAML"},
		{"wrong-schema.json", `{"schema_version":[1]}`, "Go uint64"},
		{"syntax.json", "{@", "Invalid JSON syntax near byte"},
	} {
		t.Run(row.name, func(t *testing.T) {
			env := cliTestEnv(t).With("LANGUAGE", "en")
			root := filepath.Join(env.Home, "archive")
			oldConnection := filepath.Join(root, "0", ".guildbotics/config/connections/branvil.yml")
			writeFixture(t, oldConnection, "service: branvil\n", 0o600)
			record := filepath.Join(root, "1", ".guildbotics", "config", row.name)
			writeFixture(t, record, row.sample, 0o600)
			writeFixture(t, filepath.Join(root, "1", ".guildbotics", "local", "run", "ignored.json"), `{"schema_version":999}`, 0o600)
			if err := writeBackupManifest(root, []string{filepath.Join(env.Home, "identity"), filepath.Join(env.Home, "workspace")}); err != nil {
				t.Fatal(err)
			}
			for _, action := range []string{"check", "upgrade"} {
				cmd := basetest.Command(t, "guildbotics", env, "server", "hub-data", action, "--data-dir", root)
				out, err := cmd.CombinedOutput()
				if err == nil || !strings.Contains(string(out), row.failure) || !strings.Contains(string(out), row.name) {
					t.Fatalf("%s: %v %s", action, err, out)
				}
			}
			if raw, err := os.ReadFile(oldConnection); err != nil || string(raw) != "service: branvil\n" {
				t.Fatalf("identity was changed before validation completed: %q %v", raw, err)
			}
			if err := os.Remove(record); err != nil {
				t.Fatal(err)
			}
			cmd := basetest.Command(t, "guildbotics", env, "server", "hub-data", "upgrade", "--data-dir", root)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v %s", err, out)
			}
			if _, err := os.Stat(oldConnection); !os.IsNotExist(err) {
				t.Errorf("obsolete connection remains: %v", err)
			}
			raw, err := os.ReadFile(filepath.Join(root, "0", ".guildbotics/state/schema.json"))
			var schema struct {
				Version uint64 `json:"schema_version"`
			}
			if err != nil || json.Unmarshal(raw, &schema) != nil || schema.Version != base.SharedRecordSchemaVersion {
				t.Errorf("schema was not updated: %q, %v", raw, err)
			}
		})
	}
}

func TestHubDataUpgradeReportsAnIdentityThatIsNotAMapping(t *testing.T) {
	t.Parallel()
	env := cliTestEnv(t).With("LANGUAGE", "en")
	root := filepath.Join(env.Home, "archive")
	identity := filepath.Join(root, "0", ".guildbotics", "config", "team", "members", "mira", "identity.yml")
	writeFixture(t, identity, "- fixture\n", 0o600)
	if err := writeBackupManifest(root, []string{filepath.Join(env.Home, "identity")}); err != nil {
		t.Fatal(err)
	}
	cmd := basetest.Command(t, "guildbotics", env, "server", "hub-data", "upgrade", "--data-dir", root)
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), identity) || !strings.Contains(string(out), "expected a YAML mapping") {
		t.Fatalf("upgrade: %v %s", err, out)
	}
	if data, err := os.ReadFile(identity); err != nil || string(data) != "- fixture\n" {
		t.Errorf("identity changed after a refused upgrade: %q %v", data, err)
	}
}

func TestHubDataRefusesLinksMissingRootsAndSplitScopes(t *testing.T) {
	t.Parallel()
	env := cliTestEnv(t).With("LANGUAGE", "en")
	root := filepath.Join(env.Home, "archive")
	identity := filepath.Join(root, "0", ".guildbotics")
	workspace := filepath.Join(root, "1", ".guildbotics")
	writeFixture(t, filepath.Join(identity, "state", "schema.json"), `{"schema_version":4}`, 0o600)
	if err := writeBackupManifest(root, []string{filepath.Join(env.Home, "identity"), filepath.Join(env.Home, "workspace")}); err != nil {
		t.Fatal(err)
	}
	refuse := func(action, expected string) {
		t.Helper()
		cmd := basetest.Command(t, "guildbotics", env, "server", "hub-data", action, "--data-dir", root)
		if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), expected) {
			t.Fatalf("%s: %v %s", action, err, out)
		}
	}
	refuse("check", "backup root is missing")
	project := "services:\n  ticket_service: {name: branvil, workspace: tickets}\n  code_hosting_service: {name: branvil, workspace: code}\n"
	writeFixture(t, filepath.Join(root, "1", workspaceProject), project, 0o600)
	refuse("upgrade", "tickets use workspace tickets and code hosting uses code")
	link := filepath.Join(workspace, "config", "linked.json")
	if err := os.Symlink(filepath.Join(identity, "state", "schema.json"), link); err != nil {
		t.Skipf("cannot create the fixture link: %v", err)
	}
	refuse("check", "data contains a symbolic link")
}

func TestHubDataBackupCallsTheRunningHubAndCopiesAllRegisteredRoots(t *testing.T) {
	t.Parallel()
	var requested string
	identity := t.TempDir()
	var lock sync.Mutex
	p := newCLIPeer(t, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			To        string `json:"to"`
			WithoutCI bool   `json:"without_ci_files"`
		}
		if r.Method != "POST" || r.URL.Path != "/api/v1/admin/backup" ||
			json.UnmarshalRead(r.Body, &body) != nil || !body.WithoutCI {
			t.Errorf("unexpected backup request: %s %s %+v", r.Method, r.URL.Path, body)
			http.Error(w, "invalid backup", http.StatusBadRequest)
			return
		}
		lock.Lock()
		requested = body.To
		// The Hub can still write shared records during the code host backup.
		if held, err := base.AcquireIdentityLock(identity, 0); err != nil {
			t.Errorf("locked before copy: %v", err)
		} else {
			held.Release()
		}
		lock.Unlock()
		writeFixture(t, filepath.Join(body.To, "marker"), "from code host", 0o600)
		io.WriteString(w, "{}")
	})

	first := filepath.Join(p.env.Home, "workspace")
	second := filepath.Join(p.env.Home, "workspace2")
	excluded := []string{"cache", "clones", "build-cache", "agent_environment/snapshots", "msb"}
	for _, root := range []string{identity, first, second} {
		writeFixture(t, filepath.Join(root, ".guildbotics", "config", "fixture.json"), `{"fixture":true}`, 0o600)
		for _, dir := range excluded {
			writeFixture(t, filepath.Join(root, ".guildbotics", "local", dir, "ignored"), "ignore this", 0o600)
		}
	}
	raw, err := json.Marshal([]string{second, first, identity, second})
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, filepath.Join(p.data, "workspaces.json"), string(raw), 0o600)
	// What the official Claude Code keeps on this machine stays here.
	for _, file := range []string{"claude-login.json", "volumes/gb-claude-fixture/.credentials.json"} {
		writeFixture(t, filepath.Join(p.data, "msb", file), "synthetic", 0o600)
	}
	archive := filepath.Join(p.env.Home, "archive")
	env := p.env.With(base.IdentityRootEnv, identity)
	refuseNonempty(t, env, "backup", "--to")
	out, err := basetest.Command(t, "guildbotics", env, "server", "hub-data", "backup", "--to", archive, "--without-ci-files").CombinedOutput()
	if err != nil {
		t.Fatalf("backup %v: %s", err, out)
	}
	lock.Lock()
	defer lock.Unlock()
	if requested != filepath.Join(archive, backupCodeHost) {
		t.Fatalf("backup requested at %q", requested)
	}
	copies, err := archivedRoots("en", archive)
	if err != nil || !slices.Equal(copies.Locations, []string{identity, first, second}) {
		t.Fatalf("copied roots %+v: %v", copies, err)
	}
	for _, copy := range copies.Files {
		if raw, err := os.ReadFile(filepath.Join(copy, ".guildbotics", "config", "fixture.json")); err != nil || string(raw) != `{"fixture":true}` {
			t.Errorf("layout %s: %s %v", copy, raw, err)
		}
		for _, dir := range excluded {
			if _, err := os.Stat(filepath.Join(copy, ".guildbotics", "local", dir)); !os.IsNotExist(err) {
				t.Errorf("%s in backup: %v", dir, err)
			}
		}
	}
	if err := filepath.WalkDir(archive, func(path string, _ os.DirEntry, err error) error {
		if strings.Contains(path, "claude") {
			t.Errorf("a login of Claude Code in backup: %s", path)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestUpgradeRunnerLimitsFromArchivedWorkspaces(t *testing.T) {
	env := cliTestEnv(t).With("LANGUAGE", "en")
	root := filepath.Join(env.Home, "archive")
	if err := writeBackupManifest(root, []string{filepath.Join(env.Home, "identity"), filepath.Join(env.Home, "a"), filepath.Join(env.Home, "b")}); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, filepath.Join(root, "0", ".guildbotics/state/schema.json"), "{\"schema_version\":5}", 0600)
	for i, value := range map[string]string{"1": "{cpus: 5, memory_mib: 1024}", "2": "{cpus: 1, memory_mib: 7168}"} {
		writeFixture(t, filepath.Join(root, i, ".guildbotics/config/intelligences/agent_environment.yml"), "resources: "+value+"\ndns: {nameservers: host}\n", 0600)
	}
	path := branvil.Layout(filepath.Join(root, backupCodeHost)).ConfigFile()
	writeFixture(t, path, "[ci.executor]\nmax_jobs=3\ncpu_multiplier_percent=150\n[ci.runner_limits.remote]\nmax_jobs=2\nmax_cpus=4\nmax_memory_mib=4096\nwork_quota_mib=4096\nmax_timeout_secs=60\ncache_max_mib=0\ncpu_multiplier_percent=100\n", 0600)
	for i, action := range []string{"check", "upgrade", "check", "upgrade"} {
		cmd := basetest.Command(t, "guildbotics", env, "server", "hub-data", action, "--data-dir", root)
		out, err := cmd.CombinedOutput()
		if err != nil {
			if i == 0 && strings.Contains(string(out), "hub-data upgrade") && strings.Contains(string(out), "agent_environment.yml") {
				continue
			}
			t.Fatalf("%s: %v %s", action, err, out)
		}
		if i == 0 {
			t.Fatal("check accepted old workspace resources")
		}
	}
	for _, i := range []string{"1", "2"} {
		data, err := os.ReadFile(filepath.Join(root, i, ".guildbotics/config/intelligences/agent_environment.yml"))
		if err != nil || bytes.Contains(data, []byte("resources")) || !bytes.Contains(data, []byte("nameservers")) {
			t.Fatalf("declaration %s: %v %s", i, err, data)
		}
		marker, err := os.ReadFile(filepath.Join(root, i, ".guildbotics/state/schema.json"))
		var version struct {
			Schema uint64 `json:"schema_version"`
		}
		if err != nil || json.Unmarshal(marker, &version) != nil || version.Schema <= 5 {
			t.Fatalf("old build would accept %s: %v", marker, err)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(data), "cpu_multiplier_percent") {
		t.Fatalf("%v %s", err, data)
	}
	cfg, err := branvil.LoadConfig("", filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	settings, err := ci.ParseConfig(cfg.CI)
	if err != nil {
		t.Fatal(err)
	}
	if settings.Executor.MaxMemberRuns != 3 || settings.Executor.MaxJobs != 3 || settings.Executor.MemberCPUs != 5 || settings.Executor.MemberMemoryMiB != 7168 {
		t.Fatalf("%+v", settings.Executor)
	}
	remote := settings.RunnerLimits["remote"].Limits
	if remote.MaxMemberRuns != 2 || remote.MaxJobs != 2 || remote.MemberCPUs != 5 || remote.MemberMemoryMiB != 7168 {
		t.Fatalf("%+v", remote)
	}
}

func TestHubDataUpgradeWithoutGit(t *testing.T) {
	t.Parallel()
	env := cliTestEnv(t).With("PATH", t.TempDir(), "LANGUAGE", "en")
	root := filepath.Join(env.Home, "archive")
	if err := writeBackupManifest(root, []string{filepath.Join(env.Home, "identity")}); err != nil {
		t.Fatal(err)
	}
	connection := filepath.Join(root, "0", ".guildbotics/config/connections/branvil.yml")
	writeFixture(t, connection, "service: branvil\n", 0o600)
	upgrade := func() ([]byte, error) {
		return basetest.Command(t, "guildbotics", env, "server", "hub-data", "upgrade", "--data-dir", root).CombinedOutput()
	}
	layout := branvil.Layout(filepath.Join(root, backupCodeHost))
	if err := os.MkdirAll(filepath.Dir(layout.DB()), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(layout.DB(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{layout.DB(), layout.Redb()} {
		if path == layout.Redb() {
			writeFixture(t, path, "fixture", 0o600)
		}
		if out, err := upgrade(); err == nil || !bytes.Contains(out, []byte("git")) {
			t.Fatalf("%s: %v %s", path, err, out)
		}
		if _, err := os.Stat(connection); err != nil {
			t.Fatal("identity changed before Git lookup", err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := upgrade(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
}

func TestHubDataCheckUsesRegistryWithoutExecutionAssignment(t *testing.T) {
	t.Parallel()
	env := cliTestEnv(t).With("LANGUAGE", "en", base.IdentityRootEnv, t.TempDir())
	root := realTempDir(t)
	data := filepath.Join(root, "data")
	env = env.With(base.HomeEnv, root)
	orphan := realTempDir(t)
	writeFixture(t, filepath.Join(orphan, ".guildbotics", "config", "orphan.json"), "{@", 0600)
	if err := workspace.Register(data, orphan); err != nil {
		t.Fatal(err)
	}
	check := func() ([]byte, error) {
		return basetest.Command(t, "guildbotics", env, "server", "hub-data", "check").CombinedOutput()
	}
	if out, err := check(); err == nil || !bytes.Contains(out, []byte("orphan.json")) {
		t.Fatalf("registered: %v %s", err, out)
	}
	if _, err := workspace.Unregister(data, orphan); err != nil {
		t.Fatal(err)
	}
	if out, err := check(); err != nil {
		t.Fatalf("removed: %v %s", err, out)
	}
}

func TestHubDataUpgradesMemberSettingsOnBackup(t *testing.T) {
	t.Parallel()
	env := cliTestEnv(t).With("LANGUAGE", "en")
	root := filepath.Join(env.Home, "archive")
	id := filepath.Join(root, "0")
	workspace := filepath.Join(root, "1", ".guildbotics/config")
	identity := filepath.Join(id, ".guildbotics/config/team/members/mira/identity.yml")
	participation := filepath.Join(workspace, "team/members/mira/member.yml")
	oldIdentity := "person_id: mira\nname: Mira\nperson_type: agent\nspeaking_style: concise\naccount_info: {git_email: mira@example.org}\nrelationships: peers\nprofile: {character: {traits: [kind]}, custom: keep}\n"
	oldMember := "is_active: true\nprofile: {roles: {engineer: {}}}\nmessage_channels: [{name: room}]\nroutine_commands: [daily]\n"
	writeFixture(t, identity, oldIdentity, 0600)
	kept := os.FileMode(0400)
	if runtime.GOOS == "windows" {
		kept = 0666 // Windows has no modes, and replaces no read-only file.
	}
	writeFixture(t, participation, oldMember, kept)
	writeFixture(t, filepath.Join(workspace, "team/project.yml"), "name: Example\nlanguage: en\n", 0600)
	roles := filepath.Join(workspace, "roles/default.yml")
	writeFixture(t, roles, "[", 0600)
	marker := filepath.Join(id, ".guildbotics/state/schema.json")
	writeFixture(t, marker, `{"schema_version":6}`, 0600)
	if err := writeBackupManifest(root, []string{filepath.Join(env.Home, "identity"), filepath.Join(env.Home, "workspace")}); err != nil {
		t.Fatal(err)
	}
	run := func(action string, success bool) {
		t.Helper()
		out, err := basetest.Command(t, "guildbotics", env, "server", "hub-data", action, "--data-dir", root).CombinedOutput()
		if (err == nil) != success {
			t.Fatalf("%s: %v %s", action, err, out)
		}
	}
	run("check", false)
	invalid := filepath.Join(workspace, "broken.yml")
	writeFixture(t, invalid, "[", 0600)
	run("upgrade", false)
	for path, want := range map[string]string{identity: oldIdentity, participation: oldMember, marker: `{"schema_version":6}`} {
		if raw, err := os.ReadFile(path); err != nil || string(raw) != want {
			t.Fatalf("changed %s: %v", path, err)
		}
	}
	if err := os.Remove(invalid); err != nil {
		t.Fatal(err)
	}
	run("upgrade", true)
	run("check", true)
	team, err := config.LoadTeam(workspace, id)
	if err != nil || len(team.Members) != 1 || team.Members[0].Name != "Mira" {
		t.Fatal(team, err)
	}
	for path, want := range map[string]string{
		identity:      `{"account_info":{"git_email":"mira@example.org"},"name":"Mira","person_id":"mira","person_type":"agent","profile":{"custom":"keep"},"speaking_style":"concise"}`,
		participation: `{"is_active":true,"message_channels":[{"name":"room"}],"routine_commands":["daily"]}`,
		roles:         "["} {
		if raw, err := os.ReadFile(path); err != nil || string(raw) != want {
			t.Fatalf("%s: %s %v", path, raw, err)
		}
	}
	if info, err := os.Stat(participation); err != nil || info.Mode().Perm() != kept {
		t.Fatalf("changed member permissions: %v %v", info, err)
	}
	if err := os.Chmod(participation, 0600); err != nil {
		t.Fatal(err)
	}
	checkVersion := func() {
		t.Helper()
		var schema struct {
			Version int `json:"schema_version"`
		}
		if raw, err := os.ReadFile(marker); err != nil || json.Unmarshal(raw, &schema) != nil || schema.Version <= 6 {
			t.Fatalf("old build would accept %s", raw)
		}
	}
	checkVersion()
	// A workspace can retain participation after identity removal.
	if err := os.RemoveAll(filepath.Dir(identity)); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, marker, `{"schema_version":6}`, 0600)
	writeFixture(t, participation, oldMember, 0600)
	run("upgrade", true)
	checkVersion()
}

func TestHubDataMovesCodeScanningRecordsToTheRegisteredCommand(t *testing.T) {
	t.Parallel()
	// A dismissal whose answer was lost, in the analysis of pull requests,
	// and a question that waits for the owner, in the daily one.
	const asked = `{"alert":{"number":7},"intent":{"state":"dismissed"},"pull":1,"repository":"Org/One","revision":3}`
	const waiting = `{"alert":{"number":7},"asked_at":"2026-12-25T01:00:00Z","pull":0,"repository":"org/two","revision":9,"ticket":4}`
	const head = "0123456789012345678901234567890123456789"
	const settings = "# kept\n[upstream]\npoll_idle_secs = 600\n\n[storage]\nread_concurrency = 3\n"
	const section = "\n[[upstream.code_scanning]]\nrepository = \"Org/One\"\naccount = \"mira\"\n\n[[upstream.code_scanning]]\nrepository = \"org/two\"\naccount = \"mira\"\ndaily = true\n"
	env := cliTestEnv(t).With("LANGUAGE", "en")
	w := branviltest.NewWorld(t, func(data string) { writeFixture(t, branvil.Layout(data).ConfigFile(), settings, 0o600) })
	w.PushChange("fix", "README.md", "changed")
	w.OpenPull("fix", nil)
	// One that was never published.
	w.PushChange("draft", "README.md", "drafted")
	w.OpenPull("draft", nil)
	archive, live := filepath.Join(env.Home, "archive"), filepath.Join(env.Home, "live")
	for _, root := range []string{archive, live} {
		writeFixture(t, filepath.Join(root, "0", ".guildbotics/state/schema.json"), `{"schema_version":7}`, 0o600)
		if err := writeBackupManifest(root, []string{filepath.Join(env.Home, "identity")}); err != nil {
			t.Fatal(err)
		}
	}
	w.Want(200, "POST", "/admin/backup", w.Owner, map[string]any{"to": filepath.Join(archive, backupCodeHost)})
	w.Stop()
	if err := os.Rename(w.Data, filepath.Join(live, backupCodeHost)); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{archive, live} {
		host := filepath.Join(root, backupCodeHost)
		writeFixture(t, branvil.Layout(host).ConfigFile(), settings+section, 0o600)
		branviltest.Downgrade(t, host, 60, func(w *store.Writer) error {
			repos, err := store.PrefixAll[branvil.Repo](&w.Reader, store.Repos, nil)
			if err != nil {
				return err
			}
			repo := repos[0]
			repo.Upstream = &branvil.Upstream{Provider: "github", Repository: "Org/One"}
			item := store.Key{}.S(repo.ID).U(1)
			var pull branvil.Pull
			_, err = w.Get(store.Pulls, item, &pull)
			published := jsontext.Value(`{"code_scanning":{"head_sha":"` + head + `"},"number":5,"provider":"github"}`)
			pull.Upstream = &published
			landing := func(more string) []byte {
				return []byte(`{"repo":"` + repo.ID + `","number":1,"head_sha":"` + head + `","base_sha":"","conflicts":[],"required_jobs":[],"told":[],"notified_at":null,"error":null,` + more + `}`)
			}
			scans := store.Key{}.S("code_scanning").S(repo.ID)
			_, unpublished := w.Del(store.Landing, store.Key{}.S(repo.ID).U(2))
			return errors.Join(err, unpublished, w.Put(store.Repos, store.Key{}.S(repo.ID), repo), w.Put(store.Pulls, item, pull),
				w.PutRaw(store.Landing, item, landing(`"code_scanning_told":"`+head+`:7"`)),
				w.PutRaw(store.Landing, scans.U(7), landing(`"code_scanning":`+asked)),
				w.PutRaw(store.Landing, store.Key{}.S("code_scanning").S("repo_gone").U(7), landing(`"code_scanning":`+waiting)))
		})
	}
	run := func(success bool, args ...string) string {
		t.Helper()
		out, err := basetest.Command(t, "guildbotics", env, append([]string{"server", "hub-data"}, args...)...).CombinedOutput()
		if (err == nil) != success {
			t.Fatalf("%v: %v %s", args, err, out)
		}
		return string(out)
	}
	verify := func(root string) {
		t.Helper()
		run(true, "check", "--data-dir", root)
		layout := branvil.Layout(filepath.Join(root, backupCodeHost))
		if raw, err := os.ReadFile(layout.ConfigFile()); err != nil || strings.TrimSpace(string(raw)) != strings.TrimSpace(settings) {
			t.Fatalf("settings: %s, %v", raw, err)
		}
		if version, err := store.Version(layout.DB()); err != nil || version <= 60 {
			t.Fatalf("the previous build would accept version %d: %v", version, err)
		}
		got, err := json.Marshal([]any{branviltest.Records(t, layout.DB(), store.Registered), branviltest.Records(t, layout.DB(), store.Landing),
			branviltest.Records(t, layout.DB(), store.Pulls)[0].(map[string]any)["upstream"]}, json.Deterministic(true))
		if err != nil {
			t.Fatal(err)
		}
		repo := branviltest.Records(t, layout.DB(), store.Repos)[0].(map[string]any)["id"].(string)
		want := `[[{"revision":1,"value":{"legacy":[` + asked + `],"told":{"1":"` + head + `"}}},{"revision":1,"value":{"legacy":[` + waiting + `],"told":{}}}],` +
			`[{"base_sha":"","conflicts":[],"error":null,"head_sha":"` + head + `","notified_at":null,"number":1,"repo":"` + repo + `","required_jobs":[],"told":[]}],{"number":5,"provider":"github"}]`
		if string(got) != want {
			t.Fatalf("records:\n%s\nwant:\n%s", got, want)
		}
	}
	run(false, "check", "--data-dir", live)
	layout := branvil.Layout(filepath.Join(live, backupCodeHost))
	broken := settings + section + "[unknown]\n"
	writeFixture(t, layout.ConfigFile(), broken, 0o600)
	before, err := os.ReadFile(layout.DB())
	if err != nil {
		t.Fatal(err)
	}
	if out := run(false, "upgrade", "--data-dir", live); !strings.Contains(out, "config.toml") || !strings.Contains(out, "unknown") {
		t.Fatalf("the failure does not name the setting: %s", out)
	}
	for path, want := range map[string]string{layout.DB(): string(before), layout.ConfigFile(): broken} {
		if raw, err := os.ReadFile(path); err != nil || string(raw) != want {
			t.Fatalf("the failed upgrade changed %s: %v", path, err)
		}
	}
	writeFixture(t, layout.ConfigFile(), settings+section, 0o600)
	for range 2 {
		run(true, "upgrade", "--data-dir", live)
		verify(live)
	}
	target := filepath.Join(env.Home, "target")
	run(true, "restore", "--from", archive, "--data-dir", target)
	verify(target)
}

// Version 61 kept the notice of a repair on its ticket until the webhook had
// it.
func TestHubDataMovesTheUnsentNoticesOfRepairs(t *testing.T) {
	t.Parallel()
	env := cliTestEnv(t).With("LANGUAGE", "en")
	w := branviltest.NewWorld(t, nil)
	w.SeedRepair("mira")
	w.Ticket("Another")
	archive, live := filepath.Join(env.Home, "archive"), filepath.Join(env.Home, "live")
	for _, root := range []string{archive, live} {
		writeFixture(t, filepath.Join(root, "0", ".guildbotics/state/schema.json"), `{"schema_version":7}`, 0o600)
		if err := writeBackupManifest(root, []string{filepath.Join(env.Home, "identity")}); err != nil {
			t.Fatal(err)
		}
	}
	w.Want(200, "POST", "/admin/backup", w.Owner, map[string]any{"to": filepath.Join(archive, backupCodeHost)})
	w.Stop()
	if err := os.Rename(w.Data, filepath.Join(live, backupCodeHost)); err != nil {
		t.Fatal(err)
	}
	db := branvil.Layout(filepath.Join(live, backupCodeHost)).DB()
	tickets := branviltest.Records(t, db, store.Tickets)
	previous := func(root string, notice any) {
		host := filepath.Join(root, backupCodeHost)
		branviltest.EditRecords(t, branvil.Layout(host).DB(), store.Tickets, func(v map[string]any) {
			if repair, ok := v["repair"].(map[string]any); ok {
				repair["notice"] = notice
			}
		})
		branviltest.Downgrade(t, host, 61, func(*store.Writer) error { return nil })
	}
	const url = "http://127.0.0.1:1/workspaces/acme/repos/demo/tickets/1"
	const notice = "Main verification failed\nRange: a..b\nRepair ticket: " + url + ", assigned to mira"
	run := func(success bool, args ...string) {
		t.Helper()
		out, err := basetest.Command(t, "guildbotics", env, append([]string{"server", "hub-data"}, args...)...).CombinedOutput()
		if (err == nil) != success {
			t.Fatalf("%v: %v %s", args, err, out)
		}
	}
	verify := func(root string) {
		t.Helper()
		run(true, "check", "--data-dir", root)
		db := branvil.Layout(filepath.Join(root, backupCodeHost)).DB()
		if version, err := store.Version(db); err != nil || version <= 61 {
			t.Fatalf("the previous build would accept version %d: %v", version, err)
		}
		if got := branviltest.Records(t, db, store.Tickets); !reflect.DeepEqual(got, tickets) {
			t.Errorf("tickets: %v, want %v", got, tickets)
		}
		notices := branviltest.Records(t, db, store.Notices)
		if len(notices) != 1 {
			t.Fatalf("notices: %v", notices)
		}
		if n := notices[0].(map[string]any); n["kind"] != nil || n["title"] != "Main verification failed" || n["url"] != url || n["unsent"] != true {
			t.Errorf("notice: %v", n)
		}
	}
	current, err := os.ReadFile(db)
	if err != nil {
		t.Fatal(err)
	}
	previous(live, 5)
	broken, err := os.ReadFile(db)
	if err != nil {
		t.Fatal(err)
	}
	run(false, "check", "--data-dir", live)
	run(false, "upgrade", "--data-dir", live)
	if raw, err := os.ReadFile(db); err != nil || !bytes.Equal(raw, broken) {
		t.Fatalf("the failed upgrade changed the store: %v", err)
	}
	writeFixture(t, db, string(current), 0o600)
	previous(live, notice)
	previous(archive, notice)
	for range 2 {
		run(true, "upgrade", "--data-dir", live)
		verify(live)
	}
	target := filepath.Join(env.Home, "target")
	run(true, "restore", "--from", archive, "--data-dir", target)
	verify(target)
}

func TestBackupHoldsTheIdentityLockOnlyWhileCopying(t *testing.T) {
	p := newCLIPeer(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "{}")
	})
	identity, workspace, dest := t.TempDir(), t.TempDir(), filepath.Join(p.env.Home, "archive")
	raw, err := json.Marshal([]string{workspace})
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, filepath.Join(p.data, "workspaces.json"), string(raw), 0600)
	marker := filepath.Join(".guildbotics", "config", "marker")
	writeFixture(t, filepath.Join(identity, marker), "record", 0o600)
	// Hold the second root so the copy cannot finish after the first root.
	block, err := base.AcquireIdentityLock(workspace, 0)
	if err != nil {
		t.Fatal(err)
	}
	cmd := basetest.Command(t, "guildbotics", p.env.With(base.IdentityRootEnv, identity), "server", "hub-data", "backup", "--to", dest)
	if err := cmd.Start(); err != nil {
		block.Release()
		t.Fatal(err)
	}
	defer func() {
		block.Release()
		if err := cmd.Wait(); err != nil {
			t.Error(err)
		}
		if held, err := base.AcquireIdentityLock(identity, 0); err != nil {
			t.Errorf("lock retained after copy: %v", err)
		} else {
			held.Release()
		}
	}()
	branviltest.Eventually(t, "identity copy", func() bool { _, err := os.Stat(filepath.Join(dest, "0", marker)); return err == nil })
	if held, err := base.AcquireIdentityLock(identity, 0); err == nil {
		held.Release()
		t.Error("identity unlocked during copy")
	} else if !errors.As(err, new(*base.SharedWriteBusyError)) {
		t.Fatal(err)
	}
}
