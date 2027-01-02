//go:build unix

package hubcli

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/store"
)

const fakeSigningIdentity = "0123ABCD"

type scriptHub struct {
	t                       *testing.T
	root, repo, home, state string
	env                     basetest.Env
}

func newScriptHub(t *testing.T) scriptHub {
	t.Helper()
	env := cliTestEnv(t)
	root := env.Home
	repo := filepath.Join(root, "checkout")
	physicalHome := filepath.Join(root, "home with spaces")
	home := filepath.Join(root, "home link")
	tools := filepath.Join(root, "tools")
	for _, dir := range []string{physicalHome, tools, filepath.Join(root, "branvil")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(physicalHome, home); err != nil {
		t.Fatal(err)
	}
	for _, copy := range []struct{ source, target string }{
		{"../../../scripts/hub-server.sh", filepath.Join(repo, "scripts", "hub-server.sh")},
		{"../../../scripts/go-build.sh", filepath.Join(repo, "scripts", "go-build.sh")},
		{"../../../tests/fixtures/hub-tools.sh", filepath.Join(tools, "stub")},
	} {
		raw, err := os.ReadFile(copy.source)
		if err != nil {
			t.Fatal(err)
		}
		writeFixture(t, copy.target, string(raw), 0o700)
	}
	for _, tool := range strings.Fields("uname id systemctl loginctl launchctl npm node go plutil security codesign sleep") {
		if err := os.Symlink("stub", filepath.Join(tools, tool)); err != nil {
			t.Fatal(err)
		}
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(home, "Library", "Application Support", "GuildBotics", "Hub")
	h := scriptHub{t: t, root: root, repo: repo, home: home, state: state,
		env: env.With("HOME", home, "PATH", tools+":/usr/local/bin:/usr/bin:/bin",
			"FAKE_ROOT", root, "GB_TEST_ROLE", "guildbotics", "GUILDBOTICS_TEST_BINARY", program,
			"GUILDBOTICS_CODE_HOST_DATA_DIR", filepath.Join(root, "branvil"),
			"GIT_CONFIG_GLOBAL", os.DevNull, "GIT_CONFIG_NOSYSTEM", "1", "GIT_AUTHOR_NAME", "Fixture",
			"GIT_AUTHOR_EMAIL", "fixture@example.test", "GIT_COMMITTER_NAME", "Fixture",
			"GIT_COMMITTER_EMAIL", "fixture@example.test", "GIT_AUTHOR_DATE", "2001-01-01T00:00:00Z",
			"GIT_COMMITTER_DATE", "2001-01-01T00:00:00Z", "LANGUAGE", "en")}
	h.write("os", "Darwin\n")
	h.write("identities", "  1) 0123ABCD \"Apple Development: Fixture (TEAM)\"\n     1 valid identities found\n")
	writeFixture(t, filepath.Join(repo, "hub-update.json"), `{"manual_update_version":0,"instructions":null}`, 0o600)
	// A commit's archive names it in .build-commit, which the build reads.
	writeFixture(t, filepath.Join(repo, ".gitattributes"), ".build-commit export-subst\n", 0o600)
	writeFixture(t, filepath.Join(repo, ".build-commit"), "$Format:%H$\n", 0o600)
	// The microVM runtime the Hub build embeds.
	writeFixture(t, filepath.Join(home, ".microsandbox", "bin", "msb"), "msb\n", 0o700)
	writeFixture(t, filepath.Join(home, ".microsandbox", "lib", "libkrunfw.5.dylib"), "libkrunfw\n", 0o600)
	h.git("init", "-q", "-b", "main")
	h.formats(6, 6, "")
	h.commit("old", 10)
	return h
}

func (h scriptHub) write(name, value string) {
	h.t.Helper()
	writeFixture(h.t, filepath.Join(h.root, name), value, 0o600)
}

func (h scriptHub) run(env basetest.Env, program string, args ...string) ([]byte, error) {
	h.t.Helper()
	cmd := exec.CommandContext(h.t.Context(), program, args...)
	cmd.Dir, cmd.Env = h.repo, env.List()
	return cmd.CombinedOutput()
}

func (h scriptHub) git(args ...string) string {
	h.t.Helper()
	result, err := h.run(h.env, "git", args...)
	if err != nil {
		h.t.Fatalf("git %v: %v\n%s", args, err, result)
	}
	return strings.TrimSpace(string(result))
}

func (h scriptHub) formats(shared, local int, steps string) {
	for i, v := range []int{shared, local} {
		f := formats[i+1]
		writeFixture(h.t, filepath.Join(h.repo, f.path), fmt.Sprintf("const %s = %d\n", f.name, v), 0o600)
	}
	writeFixture(h.t, filepath.Join(h.repo, upgradeSource), "var upgradePath = []upgradeStep{\n"+steps+"}\n", 0o600)
}

func (h scriptHub) commit(name string, schema int) string {
	h.t.Helper()
	writeFixture(h.t, filepath.Join(h.repo, schemaSource), "const SchemaVersion = "+strconv.Itoa(schema)+"\n", 0o600)
	writeFixture(h.t, filepath.Join(h.repo, "build-id"), name+"\n", 0o600)
	h.git("add", ".")
	h.git("commit", "-qm", name)
	return h.git("rev-parse", "HEAD")
}

func (h scriptHub) operation(action string, success bool) string {
	h.t.Helper()
	env := h.env
	if action == "install" {
		env = env.With("GUILDBOTICS_HUB_SIGNING_IDENTITY", fakeSigningIdentity)
	}
	return h.operationWith(env, action, success)
}

func (h scriptHub) operationWith(env basetest.Env, action string, success bool) string {
	h.t.Helper()
	h.write("calls", "")
	h.write("actions", "")
	out, err := h.run(env, "sh", "scripts/hub-server.sh", action)
	if (err == nil) != success {
		h.t.Fatalf("%s: %v\n%s\n%s", action, err, out, h.read("actions"))
	}
	return string(out)
}

func (h scriptHub) remote() {
	h.git("clone", "--bare", ".", filepath.Join(h.root, "origin.git"))
	h.git("remote", "add", "origin", filepath.Join(h.root, "origin.git"))
}

func (h scriptHub) releases(shas ...string) {
	h.t.Helper()
	rows := make([]branvil.HubRelease, len(shas))
	for i, sha := range shas {
		rows[i] = branvil.HubRelease{Name: "release/" + sha, SHA: sha}
	}
	raw, err := json.Marshal(branvil.HubReleaseList{SinceOnMain: true, Releases: rows})
	if err != nil {
		h.t.Fatal(err)
	}
	h.write("releases", string(raw))
}

func (h scriptHub) current(want string) {
	h.t.Helper()
	raw, err := os.ReadFile(filepath.Join(h.state, "builds", "current"))
	if err != nil || !strings.Contains(string(raw), "# build: "+want+"\n") {
		h.t.Fatalf("expected %s current: %v\n%s", want, err, h.read("actions"))
	}
}

func (h scriptHub) read(name string) string {
	h.t.Helper()
	raw, err := os.ReadFile(filepath.Join(h.root, name))
	if err != nil {
		h.t.Fatal(err)
	}
	return string(raw)
}

func (h scriptHub) remove(name string) {
	h.t.Helper()
	if err := os.Remove(filepath.Join(h.root, name)); err != nil {
		h.t.Fatal(err)
	}
}

func (h scriptHub) updateState() updateState {
	h.t.Helper()
	raw, err := os.ReadFile(filepath.Join(h.state, "auto-update.json"))
	if err != nil {
		h.t.Fatal(err)
	}
	var state updateState
	if err := json.Unmarshal(raw, &state); err != nil {
		h.t.Fatal(err)
	}
	return state
}

func TestHubAutoUpdateUsesTheDeclaredGoSchema(t *testing.T) {
	source, err := os.ReadFile(filepath.Join("..", "..", "..", schemaSource))
	if err != nil {
		t.Fatal(err)
	}
	version, err := schemaVersion(string(source), "SchemaVersion")
	if err != nil || version != store.SchemaVersion {
		t.Fatalf("read schema %d, want %d: %v", version, store.SchemaVersion, err)
	}
	for _, invalid := range []string{"", "const SchemaVersion = 10\nconst SchemaVersion = 11\n", "const SchemaVersion = 010+1\n"} {
		if _, err := schemaVersion(invalid, "SchemaVersion"); err == nil {
			t.Errorf("accepted %q", invalid)
		}
	}
}

func TestHubAutoUpdateDropsUnusedStateField(t *testing.T) {
	h := newScriptHub(t)
	h.operation("install", true)
	h.remote()
	sha := h.publishCandidate("new")
	statePath := filepath.Join(h.state, "auto-update.json")
	writeFixture(t, statePath, `{"Other":{}}`, 0o600)

	cmd := basetest.Command(t, "guildbotics", h.env, "server", "hub-auto-update", "--checkout", h.repo, "--once")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("hub-auto-update: %v\n%s", err, out)
	}
	var saved map[string]any
	if err := json.Unmarshal([]byte(readHubFixture(t, statePath)), &saved); err != nil {
		t.Fatal(err)
	}
	if _, present := saved["Other"]; present || saved["attempt"] != sha || saved["result"] != "success" {
		t.Fatalf("saved update state = %v", saved)
	}
}

func TestHubScriptAutoUpdateSelectsTheLatestCompatibleRelease(t *testing.T) {
	for _, row := range []struct {
		first, latest int
		want          string
	}{{11, 12, "first"}, {10, 10, "latest"}, {12, 12, "old"}} {
		t.Run(fmt.Sprintf("%d-%d", row.first, row.latest), func(t *testing.T) {
			h := newScriptHub(t)
			h.operation("install", true)
			h.remote()
			if row.first == 11 {
				h.formats(6, 6, "\t{\"branvil\", 11, convert},\n")
			}
			first := h.commit("first", row.first)
			latest := h.commit("latest", row.latest)
			h.commit("unreleased", row.latest)
			h.git("push", "origin", "main")
			h.git("reset", "--hard", "HEAD~3")
			h.releases()
			h.operation("auto-once", true)
			h.current("old")
			h.releases(latest, first)
			h.operation("auto-once", true)
			h.current(row.want)
			switch row.want {
			case "first":
				h.operation("auto-once", true)
				h.current("first")
			case "old":
				h.operation("auto-once", true)
				if strings.Contains(h.read("actions"), "|server|stop") {
					t.Fatal("stopped for an incomplete conversion path")
				}
				notice := h.read("notifications")
				if strings.Count(notice, ": migration:") != 1 || !strings.Contains(notice, "branvil 10 → 11") {
					t.Fatalf("notifications %s", notice)
				}
			}
		})
	}
}

func TestHubScriptUpdateWaitsForManualStepsAndBuildsClients(t *testing.T) {
	h := newScriptHub(t)
	h.operation("install", true)
	h.remote()
	writeFixture(t, filepath.Join(h.repo, "hub-update.json"),
		`{"manual_update_version":1,"instructions":"https://example.com/ticket/1"}`, 0o600)
	h.commit("manual", 10)
	writeFixture(t, filepath.Join(h.repo, "hub-update.json"),
		`{"manual_update_version":2,"instructions":"https://example.com/ticket/2"}`, 0o600)
	target := h.commit("new", 10)
	h.git("push", "origin", "main")
	h.git("reset", "--hard", "HEAD~2")
	h.releases(target)
	h.operation("auto-once", true)
	h.current("old")
	pending := h.updateState().Status
	if pending == nil || pending.Manual == nil || len(pending.Manual.Steps) != 2 ||
		pending.Manual.Steps[0].Ticket != "https://example.com/ticket/1" || pending.Manual.Steps[1].Ticket != "https://example.com/ticket/2" {
		t.Fatalf("manual update %#v", pending)
	}
	confirmed, err := json.Marshal(pending.Manual)
	if err != nil {
		t.Fatal(err)
	}
	subset := *pending.Manual
	subset.Steps = subset.Steps[:1]
	partial, err := json.Marshal(subset)
	if err != nil {
		t.Fatal(err)
	}
	confirmation := filepath.Join(h.state, "auto-update-confirmed.json")
	writeFixture(t, confirmation, string(partial), 0o600)
	running := h.git("rev-parse", "HEAD")
	h.operation("auto-once", true)
	h.current("old")
	if h.git("rev-parse", "HEAD") != running || strings.Count(h.read("notifications"), "Manual update required") != 1 {
		t.Fatal("a partial confirmation unexpectedly changed the checkout or repeated the notice")
	}
	writeFixture(t, confirmation, string(confirmed), 0o600)
	h.operation("auto-once", true)
	h.current("new")
	// An update builds the clients the running version has, before it stops
	// the server; without them it does not switch.
	requireHubText(t, h.read("calls"), "|server|hub-clients|--previous|"+running+"\n")
	h.releases()
	h.operation("auto-once", true)
	h.commit("newer", 10)
	h.write("fail-clients", "")
	requireHubText(t, h.operation("update", false), "failed during building the clients for other machines")
	h.current("new")
	h.remove("fail-clients")
	h.operation("update", true)
	h.current("newer")
}

func TestHubScriptInstallWithoutReleaseExplainsHowToRetry(t *testing.T) {
	h := newScriptHub(t)
	h.git("remote", "add", "origin", "https://github.com/GuildBotics/GuildBotics.git")
	out := h.operation("install", false)
	if out != "No stable release selected. Check out a stable/* tag and run install again.\n" {
		t.Errorf("unexpected install diagnostic: %q", out)
	}
	requireHubFile(t, filepath.Join(h.state, "operation"), false)
	requireHubFile(t, h.plist(), false)
	requireHubText(t, readHubFixture(t, filepath.Join(h.state, "last-failure")), "Hub install failed")
}

func TestHubScriptFailedActivationWaitsForAnotherRelease(t *testing.T) {
	h := newScriptHub(t)
	h.operation("install", true)
	h.remote()
	target := h.commit("new", 10)
	h.git("push", "origin", "main")
	h.git("reset", "--hard", "HEAD^")
	h.releases(target)
	h.write("fail-build", "compiler diagnostic\n")
	if out := h.operation("auto-once", true); strings.Count(out, "compiler diagnostic") != 1 {
		t.Errorf("failed build output: %s", out)
	}
	h.current("old")
	if state := h.updateState(); state.Attempt != target || state.Result != "failed" || state.Failure == nil {
		t.Fatalf("failed update: %+v", state)
	}
	h.remove("fail-build")
	h.write("fail-releases", "")
	h.operation("auto-once", true)
	if status := h.updateState().Status; status == nil || status.Failure == nil || status.Failure.Stage != "releases" {
		t.Fatalf("missing release check failure: %+v", status)
	}
	h.remove("fail-releases")
	h.operation("auto-once", true)
	h.current("old")
	state := h.updateState()
	if state.Status != nil || state.Failure == nil || state.Failure.Failure == nil || state.Failure.Failure.SHA != target {
		t.Fatalf("expected the original activation failure after recovery: %+v", state)
	}
	later := h.commit("later", 10)
	h.git("push", "origin", "main")
	h.git("reset", "--hard", "HEAD^")
	h.releases(later)
	h.operation("auto-once", true)
	h.current("later")
}

func TestHubScriptPreflightFailureIsReportedAfterTheWaitFromStart(t *testing.T) {
	h := newScriptHub(t)
	h.operation("install", true)
	h.remote()
	h.git("remote", "rename", "origin", "offline")
	const reason = "preflight: git fetch exited 128"
	notifications := func() string {
		raw, err := os.ReadFile(filepath.Join(h.root, "notifications"))
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return string(raw)
	}
	// The same failure was recorded long before the Hub stopped.
	writeFixture(t, filepath.Join(h.state, "auto-update.json"),
		`{"blockers":{"preflight":{"identity":"git fetch exited 128","key":"preflight-1","since":1}}}`, 0o600)
	h.operation("auto-once", true)
	if state := h.updateState(); strings.Contains(notifications(), reason) || state.Status != nil || state.Blockers["preflight"].Key != "preflight-1" {
		t.Fatalf("reported the failure at start: %+v\n%s", state, notifications())
	}

	// The loop runs while the active build is the one it was built from.
	current := h.buildFile("current")
	built := readHubFixture(t, current)
	writeFixture(t, current, strings.Replace(built, "# source: "+h.activeSource(), "# source: .", 1), 0o700)
	h.write("actions", "")
	env := h.env.With("GUILDBOTICS_HUB_UPDATE_INTERVAL", "1", "GUILDBOTICS_HUB_WAIT_NOTICE", "1")
	cmd := basetest.Command(t, "guildbotics", env, "server", "hub-auto-update", "--checkout", h.repo)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	deadline, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	poll := time.NewTicker(20 * time.Millisecond)
	defer poll.Stop()
	ticks := func() int { return strings.Count(h.read("actions"), "|server|hub-probe|--source") }
	notified := -1
	for notified < 0 || ticks() < notified+2 {
		if notified < 0 && strings.Contains(notifications(), reason) {
			notified = ticks()
		}
		select {
		case <-deadline.Done():
			t.Fatalf("loop did not report the lasting failure:\n%s", h.read("actions"))
		case <-poll.C:
		}
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	actions := h.read("actions")
	if first := strings.Index(actions, "|server|hub-notify"); first < strings.Index(actions, "|server|hub-probe|--source") {
		t.Fatalf("the first check after start reported the failure:\n%s", actions)
	}
	if got := strings.Count(notifications(), reason); got != 1 {
		t.Fatalf("notifications: %s", notifications())
	}
	if status := h.updateState().Status; status == nil || status.Failure == nil || status.Failure.Stage != "preflight" {
		t.Fatalf("missing fetch failure: %+v", status)
	}

	writeFixture(t, current, built, 0o700)
	h.git("remote", "rename", "offline", "origin")
	h.publishCandidate("new")
	h.operation("auto-once", true)
	h.current("new")
	if state := h.updateState(); state.Status != nil || len(state.Blockers) != 0 || strings.Count(notifications(), reason) != 1 {
		t.Fatalf("stale fetch failure: %+v\n%s", state, notifications())
	}
}

func TestHubScriptResumesServiceAndDefersSnapshotCleanup(t *testing.T) {
	h := newScriptHub(t)
	h.operation("install", true)
	h.remote()
	target := h.commit("new", 10)
	h.git("push", "origin", "main")
	h.git("reset", "--hard", "HEAD^")
	h.releases(target)
	h.write("service-running", "")
	h.write("environment", `{"image":{"reference":null},"snapshot":{"state":"missing"}}`)
	h.write("obsolete-snapshot", "")
	h.operation("auto-once", true)
	h.current("new")
	if _, err := os.Stat(filepath.Join(h.root, "service-running")); err != nil {
		t.Fatal("the previously running service was not restored")
	}
	if h.updateState().Cleanup == nil {
		t.Fatal("snapshot cleanup was not deferred")
	}
	h.write("environment", `{"snapshot":{"state":"stale"}}`)
	writeFixture(t, filepath.Join(h.root, "branvil", "owner-language"), "ja", 0o600)
	h.operation("auto-once", true)
	notices := h.read("notifications")
	requireHubText(t, notices, "Snapshot is missing. Next: the server will rebuild the snapshot automatically",
		"Hub のスナップショットを確認してください\n", "スナップショットが古くなっています。サーバーが自動でスナップショットを作り直します")
	if strings.Contains(notices, "environment build") {
		t.Fatalf("automatic rebuild requested manual action:\n%s", notices)
	}
	h.releases()
	h.write("environment", `{"image":{"reference":null},"snapshot":{"state":"ready"}}`)
	h.operation("auto-once", true)
	if _, err := os.Stat(filepath.Join(h.root, "obsolete-snapshot")); !os.IsNotExist(err) || h.updateState().Cleanup != nil {
		t.Fatal("the snapshot was not pruned and recorded")
	}
}

func TestHubScriptPreflightAndRecoveryFailuresDoNotActivate(t *testing.T) {
	for _, row := range []struct{ name, marker, content, reason string }{
		{"dirty", "checkout/untracked", "new file", "Checkout has uncommitted changes"},
		{"service", "service-error", "", "current service exited 1"},
		{"image", "environment", `{"image":{"reference":"custom:latest","present":false}}`, "Custom base image is not loaded"},
		{"workspace", "fail-workspace", "", "current workspace exited 1"},
		{"recovery", "home link/Library/Application Support/GuildBotics/Hub/builds/update-from", "", "An interrupted update remains"},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := newScriptHub(t)
			h.env = h.env.With("LANGUAGE", "ja")
			h.operation("install", true)
			h.remote()
			target := h.commit("new", 10)
			h.git("push", "origin", "main")
			h.git("reset", "--hard", "HEAD^")
			h.releases(target)
			h.write(row.marker, row.content)
			for range 2 {
				h.operation("auto-once", true)
				h.current("old")
				if strings.Contains(h.read("actions"), "server|stop") || h.updateState().Attempt != "" {
					t.Fatal("activation started despite a preflight refusal")
				}
			}
			if actual := h.read("notifications"); strings.Count(actual, row.reason) != 1 {
				t.Fatalf("notifications: %s", actual)
			}
			if row.name == "image" {
				requireHubText(t, h.read("notifications"), "custom:latest. Next: load the declared image with ", "environment image load.")
			}
			h.remove(row.marker)
			h.operation("auto-once", true)
			h.current("new")
		})
	}
}

func TestHubScriptReportsAnInterruptedAttemptAndRetriesUnsentNotices(t *testing.T) {
	h := newScriptHub(t)
	h.operation("install", true)
	h.remote()
	target := h.commit("new", 10)
	h.git("push", "origin", "main")
	h.releases()
	writeFixture(t, filepath.Join(h.state, "auto-update.json"),
		`{"attempt":"`+target+`","result":"updating"}`, 0o600)
	h.write("fail-notify", "")
	h.operation("auto-once", true)
	h.current("old")
	failure := h.updateState()
	if failure.Failure == nil || failure.Failure.Failure == nil ||
		failure.Failure.Failure.SHA != target || len(failure.Pending) != 1 {
		t.Fatalf("attempt or notice lost: %+v", failure)
	}
	h.remove("fail-notify")
	// Sent while the Hub is stopped, the notice is kept once the Hub runs.
	h.write("hub-stopped", "")
	h.operation("auto-once", true)
	h.current("old")
	if state := h.updateState(); len(state.Pending) != 0 || len(state.Unstored) != 1 {
		t.Fatalf("notice sent while the Hub is stopped: %+v", state)
	}
	h.remove("hub-stopped")
	for range 2 {
		h.operation("auto-once", true)
		h.current("old")
	}
	if state := h.updateState(); len(state.Unstored) != 0 {
		t.Fatalf("notice left out of the Hub: %+v", state)
	}
	for _, file := range []string{"notifications", "stored-notices"} {
		if got := h.read(file); strings.Count(got, "Previous automatic attempt ended without an outcome") != 1 {
			t.Fatalf("%s: %s", file, got)
		}
	}
}

// The Hub may have sent a notice whose delivery ended without an answer, so a
// stopped Hub leaves it waiting, also for the next process of the updater.
func TestHubScriptKeepsANoticeOfUnknownDeliveryForTheHub(t *testing.T) {
	h := newScriptHub(t)
	h.operation("install", true)
	h.remote()
	target := h.commit("new", 10)
	h.git("push", "origin", "main")
	h.releases()
	writeFixture(t, filepath.Join(h.state, "auto-update.json"),
		`{"attempt":"`+target+`","result":"updating"}`, 0o600)
	h.write("lose-notify", "")
	h.operation("auto-once", true)
	h.remove("lose-notify")
	h.write("hub-stopped", "")
	h.operation("auto-once", true)
	if state := h.updateState(); len(state.Pending) != 1 || len(state.Asked) != 1 {
		t.Fatalf("notice did not wait for the Hub: %+v", state)
	}
	requireHubFile(t, filepath.Join(h.root, "notifications"), false)
	h.remove("hub-stopped")
	h.operation("auto-once", true)
	if state := h.updateState(); len(state.Pending) != 0 || len(state.Asked) != 0 || len(state.Unstored) != 0 {
		t.Fatalf("notice not handed to the Hub: %+v", state)
	}
	if got := h.read("notifications"); strings.Count(got, "Previous automatic attempt ended without an outcome") != 1 {
		t.Fatalf("notifications: %s", got)
	}
}

func TestHubScriptIgnoresPriorAttemptsSupersededByAManualActivation(t *testing.T) {
	for _, known := range []bool{true, false} {
		t.Run(strconv.FormatBool(known), func(t *testing.T) {
			h := newScriptHub(t)
			h.operation("install", true)
			h.remote()
			first := h.commit("first", 10)
			h.commit("current", 10)
			h.git("push", "origin", "main")
			h.operation("update", true)
			if !known {
				first = strings.Repeat("a", 40)
			}
			writeFixture(t, filepath.Join(h.state, "auto-update.json"),
				`{"attempt":"`+first+`","result":"updating","update_failure":{"kind":"failed","sha":"`+first+`","stage":"update","reason":"fixture","next":"fixture"}}`, 0o600)
			latest := h.commit("later", 10)
			h.git("push", "origin", "main")
			h.git("reset", "--hard", "HEAD^")
			h.releases(latest)
			h.operation("auto-once", true)
			h.current("later")
			if state := h.updateState(); state.Failure != nil || state.Result != "success" {
				t.Fatalf("past attempt remained visible: %+v", state)
			}
			if _, err := os.Stat(filepath.Join(h.root, "notifications")); !os.IsNotExist(err) {
				t.Fatal("the old attempt generated a notice")
			}
		})
	}
}

func TestHubScriptRehearsesBeforeStopAndKeepsRunningOnFailure(t *testing.T) {
	for _, failed := range []bool{false, true} {
		t.Run(strconv.FormatBool(failed), func(t *testing.T) {
			h := newScriptHub(t)
			h.operation("install", true)
			h.commit("new", 10)
			if failed {
				h.write("fail-gb-rehearsal", "")
			}
			h.operation("update", !failed)
			log := h.read("actions")
			restore := strings.Index(log, "old|server|hub-data|restore")
			check := strings.Index(log, "new|server|hub-data|upgrade")
			stop := strings.Index(log, "old|server|stop")
			if restore < 0 || check < restore {
				t.Fatalf("rehearsal was not ordered before activation:\n%s", log)
			}
			if failed {
				h.current("old")
				if stop != -1 {
					t.Fatalf("failed rehearsal stopped the Hub:\n%s", log)
				}
			} else {
				h.current("new")
				if stop < check {
					t.Fatalf("Hub stopped before rehearsal:\n%s", log)
				}
			}
		})
	}
}

func TestReleaseCheckAfterSuccessfulUpdate(t *testing.T) {
	h := newScriptHub(t)
	h.operation("install", true)
	h.remote()
	sha := h.publishCandidate("new")
	h.operation("auto-once", true)
	h.write("fail-releases", "")
	h.operation("auto-once", true)
	state := h.updateState()
	if state.Attempt != sha || state.Result != "success" || state.Status == nil || state.Status.Failure == nil {
		t.Fatalf("missing check failure after successful update: %+v", state)
	}
	if failure := state.Status.Failure; failure.Stage != "releases" || failure.SHA != "" || strings.Contains(h.read("notifications"), sha) {
		t.Fatalf("state=%+v notification=%s", state, h.read("notifications"))
	}
	h.remove("fail-releases")
	h.operation("auto-once", true)
	if state := h.updateState(); state.Status != nil || len(state.Blockers) != 0 {
		t.Fatalf("after recovery: %+v", state)
	}
}

func TestHubRequiredStart(t *testing.T) {
	for _, change := range []bool{false, true} {
		t.Run(strconv.FormatBool(change), func(t *testing.T) {
			h := newScriptHub(t)
			h.operation("install", true)
			h.remote()
			v := 10
			if change {
				v++
				h.formats(6, 6, "\t{\"branvil\", 11, convert},\n")
			}
			writeFixture(t, filepath.Join(h.repo, "hub-required-runs"), "Refresh indexes\n", 0o600)
			writeFixture(t, filepath.Join(h.repo, ".gitattributes"), ".build-commit export-subst\nhub-required-runs -diff\n", 0o600)
			h.commit("declare", v)
			writeFixture(t, filepath.Join(h.repo, "hub-required-runs"), "Refresh indexes\nUpdate clients\n", 0o600)
			h.commit("second", v)
			required := h.commit("required", v)
			latest := h.commit("latest", v)
			h.git("push", "origin", "main")
			h.git("reset", "--hard", "HEAD~4")

			h.releases(latest, required)
			h.operation("auto-once", true)
			h.current("required")
			requireHubText(t, h.read("actions"), "Refresh indexes", "Update clients")
			h.releases(latest)
			h.operation("auto-once", true)
			h.current("latest")
		})
	}
}

func TestHubRequiredStartRetry(t *testing.T) {
	h := newScriptHub(t)
	h.operation("install", true)
	h.remote()
	writeFixture(t, filepath.Join(h.repo, "hub-required-runs"), "Refresh indexes\n", 0o600)
	broken := h.commit("broken", 10)
	fixed := h.commit("fixed", 10)
	latest := h.commit("latest", 10)
	h.git("push", "origin", "main")
	h.git("reset", "--hard", "HEAD~3")
	h.write("fail-start", "broken")
	h.releases(broken)
	h.operation("auto-once", true)
	h.current("old")
	requireHubText(t, h.read("notifications"), "next release")
	h.releases(latest, fixed, broken)
	h.operation("auto-once", true)
	h.current("fixed")
	requireHubText(t, h.read("actions"), "Refresh indexes")
	h.releases(latest)
	h.operation("auto-once", true)
	h.current("latest")
}

func TestHubUpgradePath(t *testing.T) {
	for _, tc := range []struct {
		name  string
		count int
		fail  bool
	}{{"single", 1, false}, {"multiple", 2, false}, {"rollback", 2, true}, {"startup", 2, true}, {"interrupt", 2, true}} {
		t.Run(tc.name, func(t *testing.T) {
			h := newScriptHub(t)
			h.operation("install", true)
			h.remote()
			h.write("steps", strconv.Itoa(tc.count))
			if tc.name == "interrupt" {
				h.write("interrupt", "")
			} else if tc.name == "startup" {
				h.write("fail-start", "new")
			} else if tc.fail {
				h.write("fail-middle", "")
			}
			live := filepath.Join(h.root, "live")
			h.write("live/0/.guildbotics/config/fixture.txt", "unchanged")
			if err := writeBackupManifest(live, []string{filepath.Join(h.root, "identity")}); err != nil {
				t.Fatal(err)
			}
			payload := strings.Repeat("x", 1<<20)
			var steps string
			versions := []int{10, 6, 6}
			var releases []string
			for i := 0; i < tc.count; i++ {
				for j, f := range formats {
					if i == 0 {
						h.write("live/0/"+f.key, "0"+payload)
					}
					versions[j]++
					steps += fmt.Sprintf("\t{%q, %d, convert},\n", f.key, versions[j])
					h.formats(versions[1], versions[2], steps)
					sha := h.commit("new", versions[0])
					releases = append([]string{sha}, releases...)
				}
			}
			h.git("push", "origin", "main")
			h.git("reset", "--hard", fmt.Sprintf("HEAD~%d", len(releases)))
			if tc.name == "multiple" {
				releases = releases[:1]
			}
			h.releases(releases...)
			out := h.operation("auto-once", true)
			if tc.fail {
				h.current("old")
				requireHubText(t, h.read("holder"), "42")
			} else {
				h.current("new")
				t.Log(out)
			}
			if strings.Count(h.read("actions"), "|server|stop\n") != 1 || strings.Count(h.read("actions"), "|server|hub-build-info|") != 1 || h.git("rev-parse", "HEAD") != releases[0] {
				t.Fatal(h.read("actions"))
			}
			if dirs, err := filepath.Glob(filepath.Join(live, "0", ".hub-upgrade-*")); err != nil || len(dirs) > 0 {
				t.Fatalf("staging directories: %v %v", dirs, err)
			}
			for _, f := range formats {
				want := tc.count
				if tc.fail {
					want = 0
				}
				if h.read("live/0/"+f.key) != strconv.Itoa(want)+payload {
					t.Fatal(f.key, "data mismatch")
				}
			}
		})
	}
}
