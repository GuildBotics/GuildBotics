//go:build unix

package hubcli

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/basetest"
)

func (h scriptHub) plist() string {
	return filepath.Join(h.home, "Library", "LaunchAgents", "local.guildbotics.plist")
}

func (h scriptHub) buildFile(name string) string {
	return filepath.Join(h.state, "builds", name)
}

func (h scriptHub) installWith(settings ...string) string {
	h.t.Helper()
	env := h.env.With("GUILDBOTICS_HUB_SIGNING_IDENTITY", fakeSigningIdentity).With(settings...)
	return h.operationWith(env, "install", true)
}

func readHubFixture(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func requireHubFile(t *testing.T, path string, exists bool) {
	t.Helper()
	_, err := os.Lstat(path)
	if (exists && err != nil) || (!exists && !os.IsNotExist(err)) {
		t.Fatalf("%s: want existence %t, stat returned %v", path, exists, err)
	}
}

func requireHubText(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(text, part) {
			t.Errorf("missing %q in:\n%s", part, text)
		}
	}
}

func requireHubOrder(t *testing.T, log string, events ...string) {
	t.Helper()
	remaining := log
	for _, event := range events {
		_, rest, ok := strings.Cut(remaining, event)
		if !ok {
			t.Fatalf("expected %q in order after prior events:\n%s", event, log)
		}
		remaining = rest
	}
}

func (h scriptHub) activeSource() string {
	h.t.Helper()
	for line := range strings.Lines(readHubFixture(h.t, h.buildFile("current"))) {
		if source, ok := strings.CutPrefix(strings.TrimSpace(line), "# source: "); ok {
			return source
		}
	}
	h.t.Fatal("active build did not record its source")
	return ""
}

func TestHubScriptInstallsOneSignedLaunchAgent(t *testing.T) {
	h := newScriptHub(t)
	out := h.installWith("GUILDBOTICS_SERVER_PORT", "9876")
	log := filepath.Join(h.home, "Library", "Logs", "guildbotics.log")
	requireHubText(t, readHubFixture(t, h.plist()),
		"<key>ProgramArguments</key><array><string>"+h.buildFile("current")+"</string><string>server</string><string>start</string></array>",
		"<key>PATH</key><string>"+h.env.Vars["PATH"]+"</string>",
		"<key>GUILDBOTICS_SERVER_PORT</key><string>9876</string>",
		"<key>RunAtLoad</key><true/>", "<key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>",
		"<key>ExitTimeOut</key><integer>91</integer>",
		"<key>StandardOutPath</key><string>"+log+"</string>",
		"<key>StandardErrorPath</key><string>"+log+"</string>")
	calls := h.read("calls")
	// The Hub build embeds the microVM runtime and is named by its commit.
	requireHubOrder(t, calls, "security|find-identity|-v|-p|codesigning", "npm|ci",
		"go|build|-buildvcs=false|-tags|embed_runtime|-ldflags|-s -w -X guildbotics/go/internal/base.buildVersion=0.1.0+"+h.git("rev-parse", "HEAD")+" ",
		"|-o|"+h.buildFile(h.git("rev-parse", "HEAD"))+"/guildbotics-bin.new|./go/cmd/guildbotics\n",
		"codesign|--force|-s|"+fakeSigningIdentity+"|-i|local.guildbotics|",
		"launchctl|enable|gui/1234/local.guildbotics", "launchctl|bootstrap|gui/1234|")
	if strings.Count(calls, "launchctl|bootstrap|") != 1 {
		t.Errorf("expected one bootstrap:\n%s", calls)
	}
	requireHubText(t, h.read("actions"), "old|install\n")
	requireHubText(t, out, log, "Keychain access", "Documents folder access")
	current := readHubFixture(t, h.buildFile("current"))
	requireHubText(t, current, "# build: old\n", "# signed: "+fakeSigningIdentity+" local.guildbotics\n")
	info, err := os.Lstat(h.buildFile("current"))
	if err != nil || !info.Mode().IsRegular() {
		t.Fatalf("current is not a signed copy: %v", err)
	}
	if got := readHubFixture(t, filepath.Join(h.state, "signing-identity")); got != fakeSigningIdentity+"\n" {
		t.Errorf("recorded signing identity %q", got)
	}
}

func TestHubScriptLeavesAnUnspecifiedPortToTheServer(t *testing.T) {
	h := newScriptHub(t)
	h.operation("install", true)
	plist := readHubFixture(t, h.plist())
	requireHubText(t, plist, "<key>GUILDBOTICS_CODE_HOST_DATA_DIR</key>")
	if strings.Contains(plist, "GUILDBOTICS_SERVER_PORT") {
		t.Fatalf("install supplied a port:\n%s", plist)
	}
}

func TestHubScriptRejectsInstallBeforeBuilding(t *testing.T) {
	for _, tc := range []struct {
		name, setting, value, osName, message string
	}{
		{name: "missing identity", setting: "GUILDBOTICS_HUB_SIGNING_IDENTITY", message: "GUILDBOTICS_HUB_SIGNING_IDENTITY"},
		{name: "relative code host", setting: "GUILDBOTICS_CODE_HOST_DATA_DIR", value: "relative"},
		{name: "relative home", setting: "GUILDBOTICS_HOME", value: "relative"},
		{name: "multiline home", setting: "GUILDBOTICS_HOME", value: "/hub\nstate"},
		{name: "unsupported OS", osName: "FreeBSD", message: "macOS"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newScriptHub(t)
			env := h.env.With("GUILDBOTICS_HUB_SIGNING_IDENTITY", fakeSigningIdentity)
			if tc.setting != "" {
				env = env.With(tc.setting, tc.value)
			}
			if tc.osName != "" {
				h.write("os", tc.osName+"\n")
			}
			out := h.operationWith(env, "install", false)
			if tc.message != "" {
				requireHubText(t, out, tc.message)
			}
			if calls := h.read("calls"); strings.Contains("\n"+calls, "\ngo|") || strings.Contains(calls, "npm|") || strings.Contains(calls, "launchctl|") {
				t.Fatalf("invalid install reached build or launchd:\n%s", calls)
			}
			requireHubFile(t, h.plist(), false)
		})
	}
}

func TestHubScriptLeavesOtherRunningServersAlone(t *testing.T) {
	h := newScriptHub(t)
	h.write("holder", "999\n")
	out := h.operation("install", false)
	requireHubText(t, out, "A GuildBotics server is running")
	requireHubFile(t, h.plist(), false)
	if strings.Contains(h.read("calls"), "launchctl|bootstrap") || strings.Contains(h.read("actions"), "server|stop") {
		t.Fatal("install interfered with an existing server")
	}
	h.remove("holder")
	h.operation("install", true)
	h.write("holder", "999\n")
	h.commit("new", 10)
	for _, action := range []string{"restart", "update"} {
		h.operation(action, false)
		calls := h.read("calls")
		if h.read("holder") != "999\n" || h.read("job-pid") != "42\n" ||
			strings.Contains(calls, "current|server|stop") || strings.Contains(calls, "launchctl|bootout|") {
			t.Fatalf("%s interfered with an unmanaged server:\n%s", action, calls)
		}
	}
}

func TestHubScriptReinstallsOnlyTheStoppedSameBuild(t *testing.T) {
	h := newScriptHub(t)
	h.operation("install", true)
	h.operation("install", false)
	if strings.Contains(h.read("actions"), "server|stop") || strings.Contains(h.read("calls"), "launchctl|bootout") {
		t.Fatal("reinstall stopped a running Hub")
	}
	h.remove("holder")
	h.remove("job-pid")
	const renewed = "Apple Development: Renewed (TEAM)"
	h.write("identities", "  1) 4567CDEF \""+renewed+"\"\n"+h.read("identities"))
	h.installWith("GUILDBOTICS_HUB_SIGNING_IDENTITY", renewed)
	calls := h.read("calls")
	requireHubOrder(t, calls, "launchctl|bootout|", "launchctl|enable|", "launchctl|bootstrap|")
	if strings.Contains(calls, "npm|") {
		t.Fatal("reinstall rebuilt the same revision")
	}
	current := readHubFixture(t, h.buildFile("current"))
	requireHubText(t, current, "# build: old\n", "# signed: "+renewed+" local.guildbotics\n")
	h.remove("holder")
	h.remove("job-pid")
	h.commit("new", 10)
	requireHubText(t, h.operation("install", false), "A different build is installed. Run:")
	if readHubFixture(t, h.buildFile("current")) != current || strings.Contains(h.read("calls"), "launchctl|bootstrap") {
		t.Fatal("install switched to a different revision")
	}
}

func TestHubScriptDrainsBeforeRestartAndUninstall(t *testing.T) {
	h := newScriptHub(t)
	for _, action := range []string{"update", "restart"} {
		requireHubText(t, h.operation(action, false), "Run:")
	}
	h.write("slow-bootout", "")
	h.write("fail-start", "old")
	h.operation("install", false)
	h.requireUnloads(1)
	requireHubFile(t, filepath.Join(h.root, "loaded"), false)
	h.remove("slow-bootout")
	h.remove("fail-start")
	h.operation("install", true)
	h.write("fail-stop", "")
	h.operation("restart", false)
	if calls := h.read("calls"); strings.Contains(calls, "launchctl|bootstrap") || strings.Contains(calls, "launchctl|bootout") {
		t.Fatalf("a stop failure changed the job:\n%s", calls)
	}
	h.current("old")
	if h.read("holder") != "42\n" {
		t.Fatal("stop failure lost the running Hub")
	}
	h.remove("fail-stop")
	h.write("slow-bootout", "")
	h.operation("restart", true)
	h.requireUnloads(1)
	requireHubOrder(t, h.read("calls"), "current|server|stop", "launchctl|bootout|", "sleep|1\n", "launchctl|bootstrap|")
	if h.read("holder") != "42\n" {
		t.Fatal("restart did not bring the Hub back")
	}
	h.commit("new", 10)
	h.write("fail-start", "new")
	requireHubText(t, h.operation("update", false), "The previous build is running again")
	h.requireUnloads(2)
	h.current("old")
	h.operation("uninstall", true)
	h.requireUnloads(1)
	requireHubOrder(t, h.read("calls"), "current|server|stop", "launchctl|bootout|", "sleep|1\n")
	requireHubFile(t, h.plist(), false)
	requireHubFile(t, filepath.Join(h.root, "loaded"), false)
	h.remove("fail-start")
	h.operation("install", true)
	h.remove("holder")
	h.remove("job-pid")
	h.operation("install", true)
	h.requireUnloads(1)
	if h.read("holder") != "42\n" {
		t.Fatal("reinstall did not start the new job")
	}
}

func (h scriptHub) requireUnloads(want int) {
	h.t.Helper()
	calls := h.read("calls")
	unloads := strings.Split(calls, "launchctl|bootout|")[1:]
	if len(unloads) != want {
		h.t.Fatalf("expected %d unloads:\n%s", want, calls)
	}
	for _, unload := range unloads {
		if strings.Count(unload, "sleep|1\n") != 1 {
			h.t.Fatalf("did not wait for launchd to remove each job:\n%s", calls)
		}
	}
}

func TestHubScriptSigningFailuresLeaveTheOldBuildActive(t *testing.T) {
	for _, tc := range []struct {
		name, marker, value, message string
	}{
		{"missing keychain identity", "identities", "     0 valid identities found\n", "not a valid code signing identity"},
		{"no Team ID", "no-team", "", "has no Team ID"},
		{"team changed", "team", "OTHERTEAM1", "the running build is signed for FIXTURE123"},
		{"cannot sign", "fail-sign", "", "during signing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newScriptHub(t)
			if tc.marker == "no-team" {
				h.write(tc.marker, tc.value)
				requireHubText(t, h.operation("install", false), tc.message)
				requireHubFile(t, h.plist(), false)
				requireHubFile(t, h.buildFile("current"), false)
				h.remove(tc.marker)
			}
			h.operation("install", true)
			old := readHubFixture(t, h.buildFile("current"))
			h.commit("new", 10)
			h.write(tc.marker, tc.value)
			out := h.operation("update", false)
			if tc.marker == "fail-sign" {
				out = readHubFixture(t, filepath.Join(h.state, "last-failure"))
			}
			requireHubText(t, out, tc.message)
			calls := h.read("calls")
			if tc.marker == "identities" && strings.Contains(calls, "npm|") {
				t.Fatal("update started building with an unavailable identity")
			}
			if readHubFixture(t, h.buildFile("current")) != old || h.read("holder") != "42\n" ||
				strings.Contains(calls, "current|server|stop") {
				t.Fatalf("signing failure changed the running build:\n%s", calls)
			}
			requireHubFile(t, h.buildFile("update-from"), false)
		})
	}
}

func TestHubScriptStartFailureUsesOnlyACompatibleRollback(t *testing.T) {
	for _, tc := range []struct {
		name, marker string
	}{
		{name: "compatible"},
		{name: "incompatible", marker: "change-schema"},
		{name: "ready after launchd reports exit", marker: "ready-after-exit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newScriptHub(t)
			h.operation("install", true)
			h.commit("new", 10)
			h.write("fail-start", "new")
			if tc.marker != "" {
				h.write("change-schema", "")
				h.write(tc.marker, "")
			}
			ready := tc.marker == "ready-after-exit"
			out := h.operation("update", ready)
			if ready {
				h.current("new")
				if h.read("holder") != "42\n" || strings.Contains(h.read("actions"), "new|server|stop") {
					t.Fatal("a ready candidate did not stay running")
				}
				requireHubFile(t, h.buildFile("update-from"), false)
			} else if tc.marker == "" {
				h.current("old")
				requireHubText(t, out, "The previous build is running again")
				requireHubText(t, readHubFixture(t, h.plist()), "<key>ExitTimeOut</key><integer>91</integer>")
				if h.read("holder") != "42\n" {
					t.Fatal("rollback did not restore the previous Hub")
				}
				actions := h.read("actions")
				if !strings.HasSuffix(actions, "old|server|hub-probe|--ready\nold|server|hub-probe|--source\n") ||
					strings.Contains(actions, "|environment|prune\n") || strings.Contains(actions, "|install\n") {
					t.Fatalf("unexpected actions after rollback:\n%s", actions)
				}
				requireHubFile(t, h.buildFile("update-from"), false)
				h.remove("fail-start")
				h.operation("update", true)
				h.current("new")
			} else {
				h.current("old")
				requireHubText(t, out, "cannot check the live data")
				requireHubFile(t, filepath.Join(h.root, "loaded"), false)
				requireHubFile(t, h.buildFile("update-from"), true)
				h.operation("restart", false)
				h.remove("new-schema")
				h.operation("recover", true)
				h.current("old")
				requireHubFile(t, h.buildFile("update-from"), false)
			}
		})
	}
}

func TestHubScriptRollsBackToTheRunningSignedCopy(t *testing.T) {
	h := newScriptHub(t)
	h.operation("install", true)
	old := readHubFixture(t, h.buildFile("current"))
	const other = "Apple Development: Other (TEAM)"
	h.write("identities", "  1) 4567CDEF \""+other+"\"\n"+h.read("identities"))
	h.write("team", "OTHERTEAM1")
	requireHubText(t, h.operationWith(h.env.With("GUILDBOTICS_HUB_SIGNING_IDENTITY", other), "install", false),
		"A GuildBotics server is running")
	h.remove("team")
	h.commit("new", 10)
	h.write("fail-start", "new")
	requireHubText(t, h.operation("update", false), "The previous build is running again")
	if current := readHubFixture(t, h.buildFile("current")); current != old {
		t.Fatalf("rollback did not restore the running signed copy:\n%s", current)
	}
}

func (h scriptHub) guided(settings basetest.Env, output, before, after, suffix string) {
	h.t.Helper()
	_, rest, found := strings.Cut(output, before)
	if !found {
		h.t.Fatalf("missing guidance %q in:\n%s", before, output)
	}
	command, _, found := strings.Cut(rest, after)
	if !found {
		h.t.Fatalf("unterminated guidance in:\n%s", output)
	}
	if out, err := h.run(settings, "sh", "-c", command+suffix); err != nil {
		h.t.Fatalf("guided operation: %v\n%s", err, out)
	}
}

func (h scriptHub) otherHubSettings() basetest.Env {
	other := filepath.Join(h.root, "other")
	return h.env.With("GUILDBOTICS_HOME", filepath.Join(other, "home"),
		"GUILDBOTICS_CODE_HOST_DATA_DIR", filepath.Join(other, "branvil"),
		"GUILDBOTICS_IDENTITY_ROOT", filepath.Join(other, "identity"),
		"GUILDBOTICS_SERVER_PORT", "1", "GUILDBOTICS_HUB_INSTANCE", "other")
}

func TestHubScriptUpdateRequiresTheRecordedSigningIdentity(t *testing.T) {
	h := newScriptHub(t)
	h.operation("install", true)
	if err := os.Remove(filepath.Join(h.state, "signing-identity")); err != nil {
		t.Fatal(err)
	}
	h.commit("new", 10)
	out := h.operation("update", false)
	h.current("old")
	if strings.Contains(h.read("calls"), "npm|") || h.read("holder") != "42\n" {
		t.Fatal("update proceeded without the recorded identity")
	}
	otherHub := h.otherHubSettings()
	h.guided(otherHub, out, "recorded: run ", " uninstall", " uninstall")
	requireHubFile(t, h.plist(), false)
	h.guided(otherHub, strings.ReplaceAll(out, "<identity>", fakeSigningIdentity), "then: ", " install.", " install")
	h.current("new")
	requireHubText(t, readHubFixture(t, h.plist()), "<key>GUILDBOTICS_CODE_HOST_DATA_DIR</key><string>"+
		filepath.Join(h.root, "branvil")+"</string>")
}

func TestHubScriptRetriesAfterFailedStop(t *testing.T) {
	h := newScriptHub(t)
	h.operation("install", true)
	h.commit("new", 10)
	h.write("fail-stop", "")
	requireHubText(t, h.operation("update", false), "stopping the previous build")
	h.current("old")
	requireHubFile(t, filepath.Join(h.root, "holder"), true)
	for _, name := range []string{"update-from", "update-to"} {
		requireHubFile(t, h.buildFile(name), false)
	}
	h.remove("fail-stop")
	h.operation("update", true)
	h.current("new")
}

func TestHubScriptPreservesRecoveryWhileStopDrains(t *testing.T) {
	h := linuxHub(t)
	h.operation("install", true)
	h.commit("new", 10)
	h.write("fail-stop", "")
	h.write("draining", "")
	h.operation("update", false)
	requireHubFile(t, h.buildFile("update-from"), true)
	requireHubText(t, h.operation("recover", false), "Wait")
	requireHubFile(t, h.buildFile("update-from"), true)
	h.current("old")
	h.remove("holder")
	h.remove("draining")
	h.operation("recover", true)
	h.current("new")
}

func TestHubScriptPersistentOperationNoticeRunsRecover(t *testing.T) {
	h := newScriptHub(t)
	h.operation("install", true)
	lock := filepath.Join(h.state, "operation")
	writeFixture(t, filepath.Join(lock, "live.fixture"), "", 0600)
	if err := os.Mkdir(filepath.Join(lock, "live.fixture.owner"), 0700); err != nil {
		t.Fatal(err)
	}
	h.operation("auto-once", true)
	// Age the recorded episode without waiting for the notification interval.
	state := h.updateState()
	episode := state.Blockers["operation"]
	episode.Since = 1
	state.Blockers["operation"] = episode
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, filepath.Join(h.state, "auto-update.json"), string(raw), 0600)
	h.operation("auto-once", true)
	h.guided(h.otherHubSettings(), h.read("notifications"), "Next: run ", ".\n", "")
	requireHubFile(t, lock, false)
	h.current("old")
}

func TestHubScriptRecoverLeavesUnknownOperationAlone(t *testing.T) {
	h := newScriptHub(t)
	h.operation("install", true)
	writeFixture(t, h.buildFile("update-from"), readHubFixture(t, h.buildFile("current")), 0700)
	lock := filepath.Join(h.state, "operation")
	if err := os.Mkdir(lock, 0700); err != nil {
		t.Fatal(err)
	}
	requireHubText(t, h.operation("recover", false), "Wait")
	requireHubFile(t, lock, true)
	requireHubFile(t, h.buildFile("update-from"), true)
	if h.read("actions") != "" {
		t.Fatal("recovery reached the Hub without proof of ownership")
	}
}

func TestHubScriptRecoverDuringSwitch(t *testing.T) {
	for stage, setup := range map[string]func(*testing.T) scriptHub{
		"prepare": newScriptHub, "before-stop": linuxHub, "stop": linuxHub, "upgrade": newScriptHub,
	} {
		t.Run(stage, func(t *testing.T) {
			h := setup(t)
			h.operation("install", true)
			h.commit("new", 10)
			h.write("pause-"+stage, "")
			cmd := exec.CommandContext(t.Context(), "sh", "scripts/hub-server.sh", "update")
			cmd.Dir, cmd.Env = h.repo, h.env.List()
			reader, input, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer input.Close()
			output, writer, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer output.Close()
			cmd.Stdin, cmd.Stdout, cmd.Stderr = reader, writer, writer
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			reader.Close()
			writer.Close()
			lines := bufio.NewScanner(output)
			for lines.Scan() && lines.Text() != "switching" {
				t.Log(lines.Text())
			}
			if lines.Text() != "switching" {
				t.Fatalf("update did not reach %s: %v", stage, cmd.Wait())
			}
			lock := filepath.Join(h.state, "operation")
			requireHubText(t, h.operation("recover", false), "Wait")
			requireHubFile(t, lock, true)
			stillRunning := stage == "prepare" || stage == "before-stop"
			requireHubFile(t, filepath.Join(h.root, "holder"), stillRunning)
			h.current("old")
			if err := cmd.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			_ = cmd.Wait()
			h.remove("pause-" + stage)
			// The child still owns the live operation after the shell dies.
			requireHubText(t, h.operation("recover", false), "Wait")
			input.Close()
			// The child closes its inherited output when it exits.
			for lines.Scan() {
				t.Log(lines.Text())
			}
			requireHubFile(t, lock, true)
			out := h.operation("recover", true)
			if stillRunning {
				h.current("old")
				requireHubFile(t, lock, false)
				requireHubFile(t, h.buildFile("update-from"), false)
				requireHubFile(t, h.buildFile("update-to"), false)
				if stage == "before-stop" {
					requireHubText(t, out, "not applied")
				}
				h.guided(h.otherHubSettings(), out, "Run: ", "\n", "")
			}
			h.current("new")
			requireHubFile(t, filepath.Join(h.root, "holder"), true)
			requireHubFile(t, lock, false)
			requireHubFile(t, h.buildFile("update-from"), false)
		})
	}
}

func TestHubScriptRecoversAnInterruptedActivation(t *testing.T) {
	for _, alreadyReady := range []bool{false, true} {
		t.Run(fmt.Sprintf("candidate ready %t", alreadyReady), func(t *testing.T) {
			h := newScriptHub(t)
			h.operation("install", true)
			old := readHubFixture(t, h.buildFile("current"))
			h.commit("new", 10)
			h.write("change-schema", "")
			h.operation("update", true)
			candidate := readHubFixture(t, h.buildFile("current"))
			writeFixture(t, h.buildFile("update-from"), old, 0o700)
			if !alreadyReady {
				for _, name := range []string{"holder", "job-pid", "loaded"} {
					h.remove(name)
				}
				writeFixture(t, h.buildFile("current"), old, 0o700)
				writeFixture(t, h.buildFile("update-to"), candidate, 0o700)
			}
			h.operation("recover", true)
			h.current("new")
			requireHubFile(t, h.buildFile("update-from"), false)
			requireHubFile(t, h.buildFile("update-to"), false)
			if alreadyReady {
				actions := h.read("actions")
				requireHubText(t, actions, "new|install")
				if strings.Contains(actions, "server|stop") {
					t.Fatal("recover stopped a ready candidate")
				}
				h.commit("newer", 10)
				h.write("fail-start", "newer")
				requireHubText(t, h.operation("update", false), "The previous build is running again")
				h.current("new")
			}
		})
	}
}

func TestHubScriptChecksOldDataAndReportsBackupsAfterLiveMigrationFailure(t *testing.T) {
	h := newScriptHub(t)
	h.operation("install", true)
	h.commit("new", 10)
	h.write("change-gb-schema", "")
	h.write("fail-gb-live", "")
	out := h.operation("update", false)
	requireHubText(t, out, "Backups:", "/backups")
	requireHubText(t, h.read("calls"), "launchctl|disable|", "current|server|hub-data|check")
	requireHubFile(t, filepath.Join(h.root, "holder"), false)
	requireHubFile(t, h.buildFile("update-from"), true)
}

func TestHubScriptUpdateUsesTheInstalledSettings(t *testing.T) {
	h := newScriptHub(t)
	identity := filepath.Join(h.root, "identity")
	h.installWith("GUILDBOTICS_IDENTITY_ROOT", identity)
	h.commit("new", 10)
	h.operationWith(h.env.With("GUILDBOTICS_IDENTITY_ROOT", "/unrelated/identity"), "update", true)
	plist := readHubFixture(t, h.plist())
	requireHubText(t, plist, "<key>GUILDBOTICS_IDENTITY_ROOT</key><string>"+identity+"</string>")
	if strings.Contains(plist, "/unrelated/identity") {
		t.Fatal("update used the shell's identity instead of the installed identity")
	}
	var kept strings.Builder
	for line := range strings.Lines(plist) {
		if !strings.HasPrefix(line, "<key>GUILDBOTICS_CODE_HOST_DATA_DIR</key>") {
			kept.WriteString(line)
		}
	}
	writeFixture(t, h.plist(), kept.String(), 0o600)
	h.commit("newer", 10)
	requireHubText(t, h.operation("update", false), "The LaunchAgent has no GUILDBOTICS_CODE_HOST_DATA_DIR")
	h.current("new")
	if actions := h.read("actions"); actions != "new|server|hub-probe|--source\n" {
		t.Fatalf("update changed state without the code host directory:\n%s", actions)
	}
}

func TestHubScriptKeepsTheActivatedBuildWhenAssetInstallFails(t *testing.T) {
	h := newScriptHub(t)
	h.operation("install", true)
	old := h.git("rev-parse", "HEAD")
	h.commit("new", 10)
	h.write("change-schema", "")
	h.write("fail-install", "")
	out := h.operation("update", false)
	h.current("new")
	requireHubText(t, out, "installing the CLI and skill")
	requireHubText(t, h.read("actions"), "new|environment|prune")
	requireHubFile(t, h.buildFile("update-from"), false)
	requireHubFile(t, filepath.Join(h.buildFile(old), "guildbotics-bin"), true)
	requireHubFile(t, filepath.Join(h.root, "loaded"), true)
	h.remove("fail-install")
	h.operation("update", true)
	h.current("new")
	requireHubText(t, h.read("actions"), "new|install")
	if strings.Contains(h.read("calls"), "launchctl|bootstrap") {
		t.Fatal("retrying asset installation restarted the Hub")
	}
}

func TestHubScriptKeepsTheActivatedBuildWhenSnapshotPruningFails(t *testing.T) {
	for _, action := range []string{"update", "recover ready build", "recover saved candidate"} {
		t.Run(action, func(t *testing.T) {
			h := newScriptHub(t)
			h.operation("install", true)
			old := readHubFixture(t, h.buildFile("current"))
			h.commit("new", 10)
			operation := action
			if action != "update" {
				operation = "recover"
				h.operation("update", true)
				writeFixture(t, h.buildFile("update-from"), old, 0o700)
				if action == "recover saved candidate" {
					candidate := readHubFixture(t, h.buildFile("current"))
					writeFixture(t, h.buildFile("update-to"), candidate, 0o700)
					writeFixture(t, h.buildFile("current"), old, 0o700)
					for _, name := range []string{"holder", "job-pid", "loaded"} {
						h.remove(name)
					}
				}
			}
			h.write("fail-prune", "")
			out := h.operation(operation, true)
			h.current("new")
			requireHubFile(t, h.buildFile("update-from"), false)
			requireHubOrder(t, h.read("actions"), "new|install", "new|environment|prune")
			requireHubText(t, out, " environment prune")
			h.remove("fail-prune")
			h.guided(h.otherHubSettings(), out, "run: ", "\n", "")
			requireHubText(t, h.read("settings"), "home="+filepath.Join(h.home, ".guildbotics")+" code-host="+
				filepath.Join(h.root, "branvil")+" identity=unset port=unset")
		})
	}
}

func (h scriptHub) publishCandidate(name string) string {
	h.t.Helper()
	sha := h.commit(name, 10)
	h.git("push", "origin", "main")
	h.git("reset", "--hard", "HEAD^")
	h.releases(sha)
	return sha
}

func TestHubScriptAutoUpdateSavesServiceIntentAtStop(t *testing.T) {
	for _, tc := range []struct {
		name, marker, wantBuild, wantResult string
		running, wantRunning                bool
	}{
		{"restore running service after rollback", "fail-start", "old", "failed", true, true},
		{"leave stopped service stopped on rollback", "fail-start", "old", "failed", false, false},
		{"respect a stop during build", "stop-during-build", "new", "success", true, false},
		{"respect a start during build", "start-during-build", "new", "success", false, true},
		{"old build does not report service intent", "no-service-state", "new", "success", true, false},
		{"failed build does not stop or resume service", "fail-build", "old", "failed", false, false},
		{"failed stop leaves the update retryable", "fail-stop", "old", "failed", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newScriptHub(t)
			h.operation("install", true)
			h.remote()
			h.publishCandidate("new")
			if tc.running {
				h.write("service-running", "")
			}
			value := ""
			if tc.marker == "fail-start" {
				value = "new"
				h.write("service-autostart", "")
			}
			h.write(tc.marker, value)
			h.operation("auto-once", true)
			h.current(tc.wantBuild)
			if state := h.updateState(); state.Result != tc.wantResult {
				t.Fatalf("attempt result: %q, want %q", state.Result, tc.wantResult)
			}
			requireHubFile(t, filepath.Join(h.root, "service-running"), tc.wantRunning)
			requireHubFile(t, filepath.Join(h.state, "service-before"), false)
			actions := h.read("actions")
			expectResume := tc.wantRunning && tc.marker != "fail-start"
			if strings.Contains(actions, "service|start") != expectResume {
				t.Fatalf("unexpected service resume:\n%s", actions)
			}
			if tc.marker == "fail-stop" {
				h.remove("fail-stop")
				h.guided(h.otherHubSettings(), h.read("notifications"), "Check the Hub log and run ", " if needed", "")
				h.current("new")
			}
			if tc.marker == "fail-build" {
				requireHubText(t, actions, "server|hub-phase|--clear")
				if strings.Contains(actions, "service|stop") || strings.Contains(actions, "old|server|stop") {
					t.Fatal("a failed build stopped the service or Hub")
				}
			}
		})
	}
}

func TestHubScriptResumesAnInterruptedServiceAfterTheHubReturns(t *testing.T) {
	for _, afterUpdate := range []bool{false, true} {
		t.Run(fmt.Sprintf("after update %t", afterUpdate), func(t *testing.T) {
			h := newScriptHub(t)
			h.operation("install", true)
			h.remote()
			saved := filepath.Join(h.state, "service-before")
			if afterUpdate {
				h.publishCandidate("new")
				h.write("service-running", "")
				h.write("unresponsive-after-update", "")
			} else {
				writeFixture(t, saved, `{"service_running":true}`, 0o600)
				h.releases()
				h.write("unresponsive", "")
			}
			h.operation("auto-once", true)
			requireHubFile(t, saved, true)
			if strings.Contains(h.read("actions"), "service|start") {
				t.Fatal("resumed with the Hub unavailable")
			}
			requireHubText(t, h.read("notifications"), "Server is unavailable; service resume remains pending")
			h.remove("unresponsive")
			h.operation("auto-once", true)
			requireHubFile(t, filepath.Join(h.root, "service-running"), true)
			requireHubFile(t, saved, false)
		})
	}
}

func TestHubScriptRechecksSnapshotCleanupAfterActivation(t *testing.T) {
	for _, rollback := range []bool{false, true} {
		t.Run(fmt.Sprintf("rollback %t", rollback), func(t *testing.T) {
			h := newScriptHub(t)
			h.operation("install", true)
			old := readHubFixture(t, h.buildFile("current"))
			h.remote()
			h.publishCandidate("new")
			h.write("fail-prune", "")
			obsolete := filepath.Join(h.root, "obsolete-snapshot")
			if err := os.Mkdir(obsolete, 0o700); err != nil {
				t.Fatal(err)
			}
			h.write("environment", `{"snapshot":{"state":"building"}}`)
			h.operation("auto-once", true)
			requireHubFile(t, filepath.Join(h.root, "notifications"), false)
			if rollback {
				writeFixture(t, h.buildFile("current"), old, 0o700)
				h.releases()
				h.write("environment", `{"snapshot":{"state":"ready"}}`)
			} else {
				h.write("environment", `{"snapshot":{"state":"failed"}}`)
			}
			h.operation("auto-once", true)
			if rollback {
				if strings.Contains(h.read("actions"), "|environment|prune") {
					t.Fatal("cleanup pruned the previous build's snapshots after rollback")
				}
				requireHubFile(t, obsolete, true)
			} else {
				h.operation("auto-once", true)
				if notices := h.read("notifications"); strings.Count(notices, "Snapshot build failed. Next: the server will retry automatically") != 1 {
					t.Fatalf("expected one failed snapshot notice:\n%s", notices)
				}
			}
		})
	}
}

func TestHubScriptAutoAgentKeepsTheHubRunning(t *testing.T) {
	h := newScriptHub(t)
	h.operation("install", true)
	lock := filepath.Join(h.state, "operation")
	if err := os.Mkdir(lock, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"auto-install", "auto-uninstall"} {
		requireHubText(t, h.operation(action, false), "Another Hub operation")
		if strings.Contains(h.read("calls"), "launchctl|bootout") || h.read("holder") != "42\n" {
			t.Fatalf("%s reached launchd during an active operation", action)
		}
		requireHubFile(t, lock, true)
	}
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	h.write("auto-loaded", "")
	h.operation("auto-install", true)
	agent := filepath.Join(filepath.Dir(h.plist()), "local.guildbotics.update.plist")
	checkout, err := filepath.EvalSymlinks(h.repo)
	if err != nil {
		t.Fatal(err)
	}
	requireHubText(t, readHubFixture(t, agent), "local.guildbotics.update", h.env.Vars["PATH"],
		"<key>ProgramArguments</key><array><string>"+h.buildFile("current")+
			"</string><string>server</string><string>hub-auto-update</string><string>--checkout</string><string>"+
			checkout+"</string></array>")
	requireHubText(t, h.read("calls"), "sleep|1")
	if h.read("holder") != "42\n" {
		t.Fatal("registering auto-update stopped the Hub")
	}
	h.operation("auto-uninstall", true)
	requireHubFile(t, agent, false)
	if h.read("holder") != "42\n" {
		t.Fatal("unregistering auto-update stopped the Hub")
	}
}

func TestHubScriptUsesTheAgentsIdentityForAutoUpdate(t *testing.T) {
	for _, custom := range []bool{false, true} {
		t.Run(fmt.Sprintf("custom identity %t", custom), func(t *testing.T) {
			h := newScriptHub(t)
			identity := ""
			if custom {
				identity = filepath.Join(h.root, "identity")
				h.installWith("GUILDBOTICS_IDENTITY_ROOT", identity)
			} else {
				h.operation("install", true)
			}
			h.remote()
			h.publishCandidate("new")
			h.write("fail-releases", "")
			h.operationWith(h.env.With("GUILDBOTICS_IDENTITY_ROOT", "/unrelated/identity"), "auto-once", true)
			if observed := h.read("notify-identity-root"); observed != identity+"\n" {
				t.Fatalf("notification used identity %q, want %q", observed, identity)
			}
			h.current("old")
		})
	}
}

func TestHubScriptCleanupFailuresKeepUpdatesRecoverable(t *testing.T) {
	for _, tc := range []struct{ name, marker, environment string }{
		{name: "failed status", marker: "fail-status"},
		{name: "unknown snapshot state", environment: `{"snapshot":{"state":"unknown"}}`},
		{name: "cleanup lock cannot be released", marker: "block-cleanup-unlock"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newScriptHub(t)
			h.env = h.env.With("LANGUAGE", "ja")
			h.operation("install", true)
			h.remote()
			first := h.publishCandidate("new")
			h.write("fail-prune", "")
			h.operation("auto-once", true)
			h.current("new")
			state := h.updateState()
			if _, ok := state.Blockers["snapshot"]; !ok || state.Cleanup == nil {
				t.Fatalf("failed cleanup was not recorded: %+v", state)
			}
			h.remove("fail-prune")
			h.git("merge", "--ff-only", "origin/main")
			h.publishCandidate("newer")
			if tc.marker != "" {
				h.write(tc.marker, "")
			}
			if tc.environment != "" {
				h.write("environment", tc.environment)
			}
			h.operation("auto-once", true)
			if tc.marker == "block-cleanup-unlock" {
				h.current("new")
				if h.updateState().Attempt != first {
					t.Fatal("the candidate was attempted while the cleanup lock was held")
				}
				for _, path := range []string{filepath.Join(h.state, "operation", "held"), filepath.Join(h.state, "operation")} {
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
				}
			} else {
				h.current("newer")
				notices := h.read("notifications")
				requireHubText(t, notices, "snapshot: Snapshot cleanup failed", ". Next: inspect environment status")
				if strings.Contains(notices, "preflight:") {
					t.Fatalf("snapshot cleanup was treated as preflight failure:\n%s", notices)
				}
			}
			if tc.marker != "" {
				h.remove(tc.marker)
			}
			if tc.environment != "" {
				h.remove("environment")
			}
			h.operation("auto-once", true)
			h.current("newer")
			final := h.updateState()
			if _, blocked := final.Blockers["snapshot"]; blocked || final.Cleanup != nil {
				t.Fatalf("resolved cleanup still recorded: %+v", final)
			}
		})
	}
}

func TestHubScriptKeepsTheSourceForThePreviouslyInstalledCLI(t *testing.T) {
	h := newScriptHub(t)
	h.operation("install", true)
	old := h.activeSource()
	h.write("fail-install", "")
	h.commit("new", 10)
	h.operation("update", false)
	previous := h.activeSource()
	h.commit("newer", 10)
	h.operation("update", false)
	latest := h.activeSource()
	entries, err := os.ReadDir(h.buildFile(""))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		filepath.Base(old): true, filepath.Base(previous): true, filepath.Base(latest): true,
	}
	for _, entry := range entries {
		if entry.IsDir() {
			if !want[entry.Name()] {
				t.Errorf("retained unrelated source %s", entry.Name())
			}
			delete(want, entry.Name())
		}
	}
	if len(want) != 0 {
		t.Errorf("removed sources still in use: %v", want)
	}
}

func TestHubScriptRetainsBusySourcesAcrossUpdates(t *testing.T) {
	h := newScriptHub(t)
	h.operation("install", true)
	old := h.activeSource()
	writeFixture(t, filepath.Join(h.buildFile("interrupted"), "node_modules", "fixture"), "", 0o600)
	elsewhere := t.TempDir()
	if err := os.Symlink(elsewhere, h.buildFile("linked")); err != nil {
		t.Fatal(err)
	}
	h.commit("new", 10)
	h.write("fail-start", "new")
	h.operation("update", false)
	requireHubFile(t, old, true)
	h.remove("fail-start")
	h.operation("update", true)
	newBuild := h.activeSource()
	requireHubFile(t, h.buildFile("interrupted"), false)
	requireHubFile(t, h.buildFile("linked"), true)
	requireHubFile(t, elsewhere, true)
	path := filepath.Join(old, "go.mod")
	writeFixture(t, path, "", 0o600)
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := base.TryLockWholeFile(file, true)
	if err != nil || lock == nil {
		_ = file.Close()
		t.Fatalf("lock the running source: %v", err)
	}
	t.Cleanup(func() {
		if lock != nil {
			lock.Release()
		}
	})
	for _, candidate := range []string{"newer", "newest"} {
		h.commit(candidate, 10)
		h.operation("update", true)
		requireHubText(t, h.read("calls"), "guildbotics-bin|server|hub-prune|--keep|")
	}
	requireHubFile(t, old, true)
	requireHubFile(t, newBuild, false)
	lock.Release()
	lock = nil
	newest := h.activeSource()
	h.commit("final", 10)
	h.operation("update", true)
	h.current("final")
	requireHubFile(t, newest, true)
	requireHubFile(t, old, false)
}

func TestHubPruneRemovesUnusedBuildsEvenWhenAnotherCannotBeRemoved(t *testing.T) {
	env := cliTestEnv(t)
	builds := filepath.Join(env.Home, "builds")
	for _, tree := range []string{"kept", "unused", "held-go"} {
		path := filepath.Join(builds, tree, "go.mod")
		writeFixture(t, path, "", 0o600)
		if tree == "held-go" {
			file, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			lock, err := base.TryLockWholeFile(file, true)
			if err != nil || lock == nil {
				_ = file.Close()
				t.Fatalf("hold %s: %v", path, err)
			}
			t.Cleanup(lock.Release)
		}
	}
	writeFixture(t, filepath.Join(builds, "interrupted", "fixture"), "", 0o600)
	writeFixture(t, filepath.Join(builds, "current"), "", 0o600)
	stuck := filepath.Join(builds, "a-stuck")
	if err := os.Mkdir(stuck, 0o700); err != nil {
		t.Fatal(err)
	}
	// An unopenable marker gives the same error path even when CI runs as root.
	if err := os.Symlink("go.mod", filepath.Join(stuck, "go.mod")); err != nil {
		t.Fatal(err)
	}
	elsewhere := t.TempDir()
	if err := os.Symlink(elsewhere, filepath.Join(builds, "linked")); err != nil {
		t.Fatal(err)
	}
	cmd := basetest.Command(t, "guildbotics", env, "server", "hub-prune", "--keep", "kept", builds)
	output, err := cmd.CombinedOutput()
	if err == nil || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 1 {
		t.Fatalf("hub-prune: %v\n%s", err, output)
	}
	requireHubText(t, string(output), "held-go is in use", "1 builds could not be removed")
	for _, entry := range []string{"kept", "held-go", "a-stuck", "current", "linked"} {
		requireHubFile(t, filepath.Join(builds, entry), true)
	}
	for _, entry := range []string{"unused", "interrupted"} {
		requireHubFile(t, filepath.Join(builds, entry), false)
	}
	requireHubFile(t, elsewhere, true)
}

func TestHubScriptRecordsExternalStorageAndClearsScratchBeforeUnlock(t *testing.T) {
	h := newScriptHub(t)
	storage := filepath.Join(h.root, "other disk")
	if err := os.Mkdir(storage, 0o700); err != nil {
		t.Fatal(err)
	}
	storage, err := filepath.EvalSymlinks(storage)
	if err != nil {
		t.Fatal(err)
	}
	h.installWith("GUILDBOTICS_HUB_STORAGE", storage+"/")
	held := filepath.Join(storage, "Hub")
	old := h.activeSource()
	requireHubText(t, old, filepath.Join(held, "builds")+"/")
	requireHubText(t, readHubFixture(t, h.plist()),
		"<key>GUILDBOTICS_HUB_STORAGE</key><string>"+storage+"</string>")
	requireHubFile(t, filepath.Join(held, "go", "build"), true)
	for _, tool := range []string{"tar", "rm"} {
		if err := os.Symlink("stub", filepath.Join(h.root, "tools", tool)); err != nil {
			t.Fatal(err)
		}
	}
	h.commit("new", 10)
	h.operationWith(h.env.With("GUILDBOTICS_HUB_STORAGE", "/unrelated/storage"), "update", true)
	h.current("new")
	requireHubText(t, h.activeSource(), filepath.Join(held, "builds")+"/")
	backup := filepath.Join(held, "backups")
	if entries, err := os.ReadDir(backup); err != nil || len(entries) != 1 {
		t.Fatalf("external backups: %v, %v", entries, err)
	}
	scratch := filepath.Join(held, "update-files")
	requireHubText(t, h.read("calls"), "tar|-xf|"+filepath.Join(scratch, "source.tar")+"|-C|")
	for _, step := range []string{"restore", "upgrade"} {
		build := "new"
		suffix := "|--data-dir|" + filepath.Join(scratch, "rehearsal")
		if step == "restore" {
			build = "old"
			suffix += "|--link-ci-artifacts"
		}
		actions := h.read("actions")
		found := false
		for line := range strings.Lines(actions) {
			found = found || strings.HasPrefix(line, build+"|server|hub-data|"+step+"|") &&
				strings.HasSuffix(strings.TrimSpace(line), suffix)
		}
		if !found {
			t.Errorf("%s did not use external scratch:\n%s", step, actions)
		}
	}
	requireHubFile(t, scratch, false)
	for _, name := range []string{"go", "backups", "update-files"} {
		requireHubFile(t, filepath.Join(h.state, name), false)
	}
	h.operation("restart", true)
	requireHubOrder(t, h.read("calls"), "rm|-rf|"+scratch+"\n", "rm|-rf|"+filepath.Join(h.state, "operation")+"\n")
	h.commit("newer", 10)
	h.operation("update", true)
	requireHubFile(t, old, false)
}

func TestHubScriptCopyUsesSeparateLaunchAgentAndStorage(t *testing.T) {
	h := newScriptHub(t)
	storage := filepath.Join(h.root, "storage")
	if err := os.Mkdir(storage, 0o700); err != nil {
		t.Fatal(err)
	}
	copyEnv := h.env.With("GUILDBOTICS_HUB_INSTANCE", "copy")
	copyHome := filepath.Join(h.root, "copy home")
	h.operationWith(copyEnv.With("GUILDBOTICS_HUB_SIGNING_IDENTITY", fakeSigningIdentity,
		"GUILDBOTICS_HUB_STORAGE", storage, "GUILDBOTICS_HOME", copyHome), "install", true)
	agent := filepath.Join(filepath.Dir(h.plist()), "local.guildbotics.copy.plist")
	state := filepath.Join(filepath.Dir(h.state), "Hub-copy")
	current := filepath.Join(state, "builds", "current")
	requireHubText(t, readHubFixture(t, agent),
		"<key>ProgramArguments</key><array><string>"+current+"</string>",
		filepath.Join(h.home, "Library", "Logs", "guildbotics-copy.log"))
	requireHubOrder(t, h.read("calls"),
		"codesign|--force|-s|"+fakeSigningIdentity+"|-i|local.guildbotics|",
		"launchctl|enable|gui/1234/local.guildbotics.copy", "launchctl|bootstrap|gui/1234|")
	requireHubFile(t, filepath.Join(storage, "Hub-copy", "go", "build"), true)
	requireHubFile(t, filepath.Join(storage, "Hub"), false)
	requireHubFile(t, h.plist(), false)

	old := readHubFixture(t, current)
	h.remote()
	h.publishCandidate("new")
	h.write("fail-prune", "")
	h.write("environment", `{"image":{"reference":null},"snapshot":{"state":"failed"}}`)
	out := h.operationWith(copyEnv, "auto-once", true)
	calls := h.read("calls")
	requireHubText(t, readHubFixture(t, current), "# build: new\n")
	requireHubFile(t, filepath.Join(state, "auto-update.json"), true)

	otherHub := h.otherHubSettings()
	h.remove("fail-prune")
	h.guided(otherHub, out, "run: ", "\n", "")
	wantSettings := "home=" + copyHome + " code-host=" + filepath.Join(h.root, "branvil") + " identity=unset port=unset\n"
	if got := h.read("settings"); got != wantSettings {
		t.Fatalf("copy prune guidance used settings %q, want %q", got, wantSettings)
	}
	notice := h.read("notifications")
	_, command, found := strings.Cut(notice, "To rebuild now, run ")
	command, _, ends := strings.Cut(command, " environment build --workspace ")
	requireHubText(t, notice, filepath.Join(h.root, "workspace"))
	if !found || !ends {
		t.Fatalf("missing copy build guidance:\n%s", notice)
	}
	h.remove("settings")
	// The double records the environment at the executable boundary.
	if _, err := h.run(otherHub, "sh", "-c", command+" environment build"); err == nil {
		t.Fatal("fixture unexpectedly ran a real environment build")
	}
	if got := h.read("settings"); got != wantSettings {
		t.Fatalf("copy build guidance used settings %q, want %q", got, wantSettings)
	}

	h.operationWith(copyEnv, "auto-install", true)
	calls += h.read("calls")
	agents := filepath.Dir(h.plist())
	requireHubText(t, readHubFixture(t, filepath.Join(agents, "local.guildbotics.copy.update.plist")),
		"<key>GUILDBOTICS_HUB_INSTANCE</key><string>copy</string>",
		filepath.Join(h.home, "Library", "Logs", "guildbotics-copy-update.log"))
	requireHubText(t, calls, "launchctl|enable|gui/1234/local.guildbotics.copy.update", "launchctl|bootout|gui/1234/local.guildbotics.copy\n")
	requireHubFile(t, filepath.Join(agents, "local.guildbotics.update.plist"), false)
	requireHubFile(t, h.state, false)
	if strings.Contains(calls, "gui/1234/local.guildbotics\n") || strings.Contains(calls, "gui/1234/local.guildbotics.update") {
		t.Fatalf("copy operations changed the primary agent:\n%s", calls)
	}

	pending := filepath.Join(state, "builds", "update-from")
	writeFixture(t, pending, old, 0o700)
	h.operationWith(copyEnv, "auto-once", true)
	notice = h.read("notifications")
	requireHubText(t, notice, "Hub copy copy (GUILDBOTICS_HUB_INSTANCE=copy) ")
	_, recovery, found := strings.Cut(notice, ": recovery: ")
	if !found {
		t.Fatalf("missing recovery notice:\n%s", notice)
	}
	out = h.operationWith(copyEnv, "restart", false)
	for _, guidance := range []struct{ output, before, after string }{
		{out, "Run: ", "\n"},
		{recovery, "Next: run ", ".\n"},
	} {
		writeFixture(t, pending, old, 0o700)
		h.guided(otherHub, guidance.output, guidance.before, guidance.after, "")
		requireHubFile(t, pending, false)
		if strings.Contains(h.read("calls"), "Hub-other") {
			t.Fatal("recovery guidance used another Hub's settings")
		}
	}
	for _, instance := range []string{"Copy/1", "update"} {
		env := copyEnv.With("GUILDBOTICS_HUB_INSTANCE", instance)
		requireHubText(t, h.operationWith(env, "restart", false), "GUILDBOTICS_HUB_INSTANCE must be")
		if strings.Contains(h.read("calls"), "launchctl") {
			t.Fatalf("invalid instance %q reached launchd", instance)
		}
	}
}

func TestHubScriptStopsTheOldBuildUsingTheMaintenanceEnvironment(t *testing.T) {
	for _, prefix := range []string{"release", "preview", "stable"} {
		t.Run(prefix, func(t *testing.T) {
			h := newScriptHub(t)
			h.operation("install", true)
			initial := readHubFixture(t, filepath.Join(h.activeSource(), "hub-build.json"))
			var initialBuild map[string]any
			if err := json.Unmarshal([]byte(initial), &initialBuild); err != nil || initialBuild["tag"] != nil {
				t.Fatalf("untagged build metadata: %s, %v", initial, err)
			}
			h.operation("restart", true)
			h.remote()
			sha := h.publishCandidate("new")
			tag := prefix + "/2026-11-27-1"
			h.git("tag", "-a", tag, "-m", "Published release", sha)
			h.git("push", "origin", tag)
			h.git("tag", "-d", tag)
			h.write("fail-hub-phase", "")
			h.operation("auto-once", true)
			h.current("new")
			if h.read("stop-reasons") != "restart\nupdate\n" || h.read("stop-interrupts") != "unset\n1\n" {
				t.Fatal("old build did not receive the maintenance reason and update-only interrupt")
			}
			requireHubText(t, h.read("actions"), "old|server|stop\n", "server|hub-phase|--phase|preparing|--commit|", "|--subject|")
			raw := readHubFixture(t, filepath.Join(h.activeSource(), "hub-build.json"))
			var build map[string]any
			if err := json.Unmarshal([]byte(raw), &build); err != nil || build["sha"] != sha || build["subject"] != "new" || build["tag"] != tag {
				t.Fatalf("release metadata: %s, %v", raw, err)
			}
		})
	}
}

func TestHubScriptAutoUpdateSkipsReleasesInTheRunningBuild(t *testing.T) {
	h := newScriptHub(t)
	h.operation("install", true)
	baseline := h.git("rev-parse", "HEAD")
	h.remote()
	attempted := h.commit("new", 10)
	writeFixture(t, filepath.Join(h.state, "auto-update.json"),
		`{"attempt":"`+attempted+`","result":"updating"}`, 0o600)
	h.commit("manual-recovery", 10)
	h.git("push", "origin", "main")
	manual := filepath.Join(h.root, "manual-checkout")
	h.git("worktree", "add", "--detach", manual, "HEAD")
	h.git("reset", "--hard", baseline)
	manualHub := h
	manualHub.repo = manual
	manualHub.operation("update", true)
	h.releases(attempted)
	h.operation("auto-once", true)
	h.current("manual-recovery")
	if head := h.git("rev-parse", "HEAD"); head != baseline || h.updateState().Failure != nil {
		t.Fatalf("old release changed the lagging checkout %s or recorded a failure", head)
	}
	h.git("merge", "--ff-only", "origin/main")
	next := h.commit("next-release", 10)
	h.git("push", "origin", "main")
	h.git("reset", "--hard", baseline)
	h.releases(next, attempted)
	h.operation("auto-once", true)
	h.current("next-release")
}

func TestHubScriptAutoUpdateReportsActivationFailureAndRecovery(t *testing.T) {
	h := newScriptHub(t)
	h.operation("install", true)
	h.remote()
	sha := h.publishCandidate("new")
	h.write("fail-start", "new")
	h.write("change-schema", "")
	h.operation("auto-once", true)
	h.current("old")
	requireHubFile(t, h.buildFile("update-from"), true)
	requireHubText(t, h.read("notifications"), "activating the new build", "recovery required")
	status := h.updateState().Failure
	if status == nil || status.Kind != "failed" || status.Failure == nil ||
		status.Failure.SHA != sha || status.Failure.Stage != "update" {
		t.Fatalf("activation failure was not recorded for %s: %+v", sha, status)
	}
	requireHubText(t, status.Failure.Reason, "activating the new build")
	requireHubText(t, status.Failure.Next, "recover")
}

func TestHubScriptPreUpdateErrorsKeepTheSameCandidateRetryable(t *testing.T) {
	for _, name := range []string{"workspace read", "failure record read", "intent write"} {
		t.Run(name, func(t *testing.T) {
			h := newScriptHub(t)
			h.operation("install", true)
			h.remote()
			sha := h.publishCandidate("new")
			failure := filepath.Join(h.state, "last-failure")
			switch name {
			case "workspace read":
				h.write("fail-workspace", "")
			case "failure record read":
				if err := os.Mkdir(failure, 0o700); err != nil {
					t.Fatal(err)
				}
			case "intent write":
				h.write("block-go-intent-save", "")
			}
			h.operation("auto-once", true)
			h.current("old")
			if state := h.updateState(); state.Attempt != "" || state.Result != "" {
				t.Fatalf("recorded an attempt without starting the update: %+v", state)
			}
			if strings.Contains(h.read("actions"), "server|stop") {
				t.Fatal("pre-update failure stopped the running Hub")
			}
			switch name {
			case "workspace read":
				h.remove("fail-workspace")
			case "failure record read":
				if err := os.Remove(failure); err != nil {
					t.Fatal(err)
				}
			case "intent write":
				h.remove("block-go-intent-save")
			}
			h.operation("auto-once", true)
			h.current("new")
			if state := h.updateState(); state.Result != "success" || state.Attempt != sha {
				t.Fatalf("did not retry the same candidate: %+v", state)
			}
		})
	}
}

func TestHubScriptAnObsoleteAutoUpdateLoopExits(t *testing.T) {
	h := newScriptHub(t)
	h.operation("install", true)
	env := h.env.With("GUILDBOTICS_HUB_UPDATE_INTERVAL", "1")
	cmd := basetest.Command(t, "guildbotics", env, "server", "hub-auto-update", "--checkout", h.repo)
	current := h.buildFile("current")
	built := readHubFixture(t, current)
	active := strings.Replace(built, "# source: "+h.activeSource(), "# source: .", 1)
	if active == built {
		t.Fatal("fixture has no source marker")
	}
	writeFixture(t, current, active, 0o700)
	h.write("actions", "")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	deadline, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	poll := time.NewTicker(20 * time.Millisecond)
	defer poll.Stop()
	for strings.Count(h.read("actions"), "old|server|hub-probe|--source") < 2 {
		select {
		case err := <-exited:
			t.Fatalf("the active loop exited before its second tick: %v", err)
		case <-deadline.Done():
			t.Fatal("the active loop did not reach a second tick")
		case <-poll.C:
		}
	}
	writeFixture(t, current, built, 0o700)
	select {
	case err := <-exited:
		if err != nil {
			t.Fatalf("superseded loop did not exit cleanly: %v", err)
		}
	case <-deadline.Done():
		t.Fatal("superseded loop kept running")
	}
}

func TestHubScriptPrunesOnlySupersededCompleteBackups(t *testing.T) {
	h := newScriptHub(t)
	h.operation("install", true)
	backups := filepath.Join(h.state, "backups")
	for _, year := range []int{2000, 2001, 2002, 2003} {
		path := filepath.Join(backups, fmt.Sprintf("hub-update-%d", year))
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if year != 2003 {
			writeFixture(t, filepath.Join(path, "manifest.json"), "", 0o600)
		}
	}
	h.commit("new", 10)
	h.operation("update", true)
	for _, year := range []int{2000, 2001, 2002, 2003} {
		requireHubFile(t, filepath.Join(backups, fmt.Sprintf("hub-update-%d", year)), year == 2001 || year == 2002)
	}
	if entries, err := os.ReadDir(backups); err != nil || len(entries) != 3 {
		t.Fatalf("backups: %v, %v", entries, err)
	}
}

func TestHubScriptRejectsUnavailableOrOverlappingStorage(t *testing.T) {
	h := newScriptHub(t)
	env := h.env.With("GUILDBOTICS_HUB_SIGNING_IDENTITY", fakeSigningIdentity)
	missing := filepath.Join(h.root, "missing")
	for _, tc := range []struct{ path, message string }{
		{"relative/storage", "GUILDBOTICS_HUB_STORAGE must be an absolute path."},
		{missing, "is not available"},
		{filepath.Dir(h.state) + "/", "must be outside"},
		{h.buildFile(""), "must be outside"},
		{filepath.Join(h.state, "operation"), "must be outside"},
	} {
		if err := os.MkdirAll(h.state, 0o700); err != nil {
			t.Fatal(err)
		}
		out := h.operationWith(env.With("GUILDBOTICS_HUB_STORAGE", tc.path), "install", false)
		requireHubText(t, out, tc.message)
		if strings.Contains("\n"+h.read("calls"), "\ngo|") {
			t.Fatal("invalid storage reached the build")
		}
		requireHubFile(t, filepath.Join(h.state, "operation"), false)
	}
	requireHubFile(t, filepath.Join(h.repo, "relative"), false)
	requireHubFile(t, missing, false)
	storage := filepath.Join(h.root, "disk")
	if err := os.Mkdir(storage, 0o700); err != nil {
		t.Fatal(err)
	}
	storage, err := filepath.EvalSymlinks(storage)
	if err != nil {
		t.Fatal(err)
	}
	h.installWith("GUILDBOTICS_HUB_STORAGE", storage)
	h.commit("new", 10)
	if err := os.Rename(storage, filepath.Join(h.root, "unmounted")); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"update", "restart", "recover"} {
		requireHubText(t, h.operation(action, false), "is not available")
		requireHubFile(t, storage, false)
		if strings.Contains(h.read("calls"), "server|stop") || h.read("holder") != "42\n" {
			t.Fatalf("%s stopped the Hub with storage unavailable", action)
		}
	}
	h.operation("uninstall", true)
	requireHubFile(t, h.plist(), false)
}

const fakeCreds = `#!/bin/sh
set -eu
[ "$1" = --user ] || exit 1
[ "$2" != --version ] || exit 0
case "$3" in --name=guildbotics-device|--name=guildbotics-git) ;; *) exit 1 ;; esac
case "$2" in
    encrypt) [ "$#" = 6 ] && [ "$4" = --with-key=host+tpm2 ] && [ "$5" = - ] && [ "$6" = - ] || exit 1
        base64 ;;
    decrypt) [ "$#" = 5 ] && [ "$4" = - ] && [ "$5" = - ] || exit 1
        base64 -d ;;
    *) exit 1 ;;
esac
`

func linuxHub(t *testing.T) scriptHub {
	t.Helper()
	h := newScriptHub(t)
	h.write("os", "Linux\n")
	writeFixture(t, filepath.Join(h.root, "tools", "systemd-creds"), fakeCreds, 0700)
	writeFixture(t, filepath.Join(h.home, ".microsandbox", "lib", "libkrunfw.so.5.6.1"), "libkrunfw\n", 0o600)
	h.state = filepath.Join(h.root, "state dir", "guildbotics", "Hub")
	h.env = h.env.With("XDG_STATE_HOME", filepath.Join(h.root, "state dir"), "XDG_CONFIG_HOME", filepath.Join(h.root, "config"), "LANG", "ja_JP.UTF-8")
	return h
}

func TestHubLinuxAutoInstallRequiresInstalledService(t *testing.T) {
	h := linuxHub(t)
	auto := filepath.Join(h.root, "config", "systemd", "user", "local.guildbotics.update.service")
	check := func(hasUpdater bool) {
		t.Helper()
		out := h.operation("auto-install", false)
		requireHubText(t, out, "not installed. Run:", "hub-server.sh' install")
		if strings.Contains(out, "sed:") {
			t.Fatal(out)
		}
		requireHubFile(t, auto, hasUpdater)
		h.operation("auto-uninstall", true)
		requireHubFile(t, auto, false)
	}
	check(false)
	h.operation("install", true)
	h.operation("auto-install", true)
	h.operation("uninstall", true)
	requireHubFile(t, h.buildFile("current"), true)
	check(true)
}

func TestHubLinuxInstallRequiresSleepMasks(t *testing.T) {
	h := linuxHub(t)
	const targets = "sleep.target suspend.target hibernate.target hybrid-sleep.target"
	for _, target := range strings.Fields(targets) {
		h.write(target, "static\n")
		out := h.operation("install", false)
		requireHubText(t, out, target, "root", "systemctl mask "+targets)
		if calls := h.read("calls"); strings.Contains(calls, "loginctl|") || strings.Contains(calls, "go|build") {
			t.Fatal(calls)
		}
		h.remove(target)
	}
}

func TestHubLinuxService(t *testing.T) {
	h := linuxHub(t)
	const unit = "local.guildbotics.service"
	const auto = "local.guildbotics.update.service"
	dir := filepath.Join(h.root, "config", "systemd", "user")
	home := filepath.Join(h.root, `Hub 50% "test" $data`)
	// Seed the fake backend with a recognizable, synthetic device key.
	key := base64.StdEncoding.EncodeToString(make([]byte, 32))
	encoded := base64.StdEncoding.EncodeToString([]byte(key))
	writeFixture(t, filepath.Join(home, "hub", "guildbotics-device.cred"), encoded, 0600)
	storage := t.TempDir()
	h.operationWith(h.env.With("GUILDBOTICS_HOME", home, "GUILDBOTICS_SERVER_PORT", "7890",
		"GUILDBOTICS_HUB_STORAGE", storage), "install", true)
	requireHubText(t, h.read("actions"), "old|server|hub-credentials\n")
	calls := h.read("calls")
	requireHubOrder(t, calls, "loginctl|enable-linger", "systemctl|--user|daemon-reload", "systemctl|--user|enable|--now|"+unit)
	if strings.Contains(calls, "codesign") || strings.Contains(calls, "launchctl") {
		t.Fatal(calls)
	}
	requireHubText(t, readHubFixture(t, filepath.Join(dir, unit)), "TimeoutStopSec=91", "RestartSec=15", "Restart=on-failure", "LANG=ja_JP.UTF-8", "StandardOutput=append:"+filepath.Join(h.state, "logs", "guildbotics.log"))
	h.operation("status", true)
	h.operation("restart", true)
	h.operation("auto-install", true)
	requireHubText(t, readHubFixture(t, filepath.Join(dir, auto)), "Restart=always", "hub-auto-update --checkout", "GUILDBOTICS_SERVER_PORT=7890", "LANG=ja_JP.UTF-8")
	for _, service := range []string{unit, auto} {
		contents := readHubFixture(t, filepath.Join(dir, service))
		if strings.Contains(contents, key) || strings.Contains(contents, encoded) {
			t.Fatalf("%s embeds the device credential", service)
		}
		for _, name := range []string{"guildbotics-device", "guildbotics-git"} {
			requireHubText(t, contents, "LoadCredentialEncrypted="+name+":"+strings.ReplaceAll(home, "%", "%%")+"/hub/"+name+".cred\n")
		}
	}
	h.remote()
	h.publishCandidate("new")
	h.operationWith(h.env.With("GUILDBOTICS_HOME", "/unrelated", "GUILDBOTICS_SERVER_PORT", "9999"), "auto-once", true)
	h.current("new")
	requireHubText(t, h.read("settings"), "home="+home, "port=7890")
	requireHubText(t, readHubFixture(t, filepath.Join(dir, unit)), "TimeoutStopSec=92")
	requireHubFile(t, filepath.Join(storage, "Hub", "backups"), true)
	requireHubFile(t, filepath.Join(h.state, "backups"), false)
	h.operation("auto-uninstall", true)
	h.operation("uninstall", true)
	for _, name := range []string{unit, auto} {
		requireHubFile(t, filepath.Join(dir, name), false)
	}
}

func TestHubLinuxRollback(t *testing.T) {
	h := linuxHub(t)
	h.operation("install", true)
	h.commit("new", 10)
	h.write("fail-start", "new")
	h.operation("update", false)
	h.current("old")
	requireHubText(t, h.read("holder"), "42")
	h.write("change-gb-schema", "")
	h.write("fail-gb-live", "")
	h.operation("update", false)
	requireHubText(t, h.read("calls"), "systemctl|--user|disable|local.guildbotics.service")
	requireHubFile(t, h.buildFile("update-from"), true)
	h.write("fail-start", "")
	if err := os.Remove(filepath.Join(h.root, "fail-gb-live")); err != nil {
		t.Fatal(err)
	}
	h.operation("recover", true)
	h.current("new")
}

func TestHubScriptRecoverKeepsWritesOfRestartedPreviousBuild(t *testing.T) {
	h := linuxHub(t)
	h.operation("install", true)
	writeFixture(t, h.buildFile("update-from"), readHubFixture(t, h.buildFile("current")), 0700)
	writeFixture(t, h.buildFile("update-to"), readHubFixture(t, h.buildFile("current")), 0700)
	dir := filepath.Join(h.root, ".hub-upgrade-example")
	h.write("record", "written after restart")
	h.write(".hub-upgrade-example/old.tmp", "before")
	writeFixture(t, h.buildFile("update-files.list"), dir+"\nrecord\n", 0600)
	requireHubText(t, h.operation("recover", true), "not applied")
	if got := h.read("record"); got != "written after restart" {
		t.Fatal(got)
	}
	requireHubFile(t, dir, false)
	requireHubFile(t, h.buildFile("update-files.list"), false)
	requireHubFile(t, h.buildFile("update-from"), false)
}

func TestHubScriptRecoversInterruptedFileExchange(t *testing.T) {
	for _, committed := range []bool{false, true} {
		t.Run(fmt.Sprint(committed), func(t *testing.T) {
			h := newScriptHub(t)
			h.operation("install", true)
			old := readHubFixture(t, h.buildFile("current"))
			h.commit("new", 10)
			h.operation("update", true)
			writeFixture(t, h.buildFile("update-from"), old, 0o700)
			for _, name := range []string{"holder", "job-pid", "loaded"} {
				h.remove(name)
			}
			dir := filepath.Join(h.root, ".hub-upgrade-example")
			h.write("record", "new")
			h.write(".hub-upgrade-example/old.tmp", "old")
			list := "update-files.list"
			want := "old"
			if committed {
				list += ".committed"
				want = "new"
			}
			writeFixture(t, h.buildFile(list), dir+"\nrecord\n", 0o600)
			out := h.operation("recover", true)
			if !committed {
				requireHubText(t, out, "not applied")
			}
			h.current(want)
			if got := h.read("record"); got != want {
				t.Fatalf("record=%s want %s", got, want)
			}
			requireHubFile(t, dir, false)
			requireHubFile(t, h.buildFile(list), false)
		})
	}
}

func TestHubWindowsTasks(t *testing.T) {
	h := newScriptHub(t)
	h.home = filepath.Join(h.root, "home with spaces")
	h.write("os", "MINGW64_NT-10.0\n")
	for _, tool := range []string{"powershell.exe", "gcc", "cygpath"} {
		if err := os.Symlink("stub", filepath.Join(h.root, "tools", tool)); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{"bin/msb.exe", "lib/libkrunfw.dll"} {
		writeFixture(t, filepath.Join(h.home, ".microsandbox", path), "fixture", 0700)
	}
	h.state = filepath.Join(h.home, ".guildbotics-hub", "Hub-copy")
	h.env = h.env.With("USERPROFILE", h.home, "GUILDBOTICS_HUB_INSTANCE", "copy")
	storage := t.TempDir()
	machine := filepath.Join(h.root, "Hub tools")
	identity := filepath.Join(h.root, "identity")
	settings := h.env.With("GUILDBOTICS_HOME", machine, "GUILDBOTICS_HUB_STORAGE", storage, "GUILDBOTICS_IDENTITY_ROOT", identity, "GUILDBOTICS_SERVER_PORT", "8082")
	h.write("no-hypervisor", "")
	requireHubText(t, h.operationWith(settings, "install", false), "Windows Hypervisor Platform")
	requireHubFile(t, h.state, false)
	h.remove("no-hypervisor")
	h.operationWith(settings, "install", true)
	requireHubFile(t, filepath.Join(storage, "Hub-copy", "builds", h.git("rev-parse", "HEAD"), ".hub-source.lock"), true)
	requireHubText(t, h.read("task-hub"), h.repo)
	requireHubText(t, readHubFixture(t, filepath.Join(h.state, "task.env")), "GUILDBOTICS_HOME="+machine, "GUILDBOTICS_HUB_INSTANCE=copy", "GUILDBOTICS_HUB_STORAGE="+storage)
	h.operation("status", true)
	h.write("holder", "901")
	requireHubText(t, h.operation("restart", false), "outside this scheduled task")
	if h.read("holder") != "901" {
		t.Fatal("stopped unrelated server")
	}
	h.write("holder", "42")
	h.operation("restart", true)
	h.operation("auto-install", true)
	requireHubText(t, h.read("task-update"), h.repo)
	h.remote()
	h.publishCandidate("new")
	// Only platform detection is available on the incoming PATH. Git and
	// sh have to come from the task record, as do the child settings.
	empty := t.TempDir()
	writeFixture(t, filepath.Join(empty, "uname"), "#!/bin/sh\necho MINGW64_NT-10.0\n", 0700)
	cmd := basetest.Command(t, "guildbotics", h.env.With("PATH", empty, "GUILDBOTICS_HOME", "/other", "GUILDBOTICS_SERVER_PORT", "9999"),
		"server", "hub-auto-update", "--checkout", h.repo, "--once")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	current := h.buildFile("current.exe")
	requireHubText(t, readHubFixture(t, current), "# build: new")
	h.operation("auto-once", true)
	requireHubText(t, readHubFixture(t, current), "# build: new")
	requireHubText(t, h.read("settings"), "home="+machine, "identity="+identity, "port=8082")
	requireHubFile(t, filepath.Join(storage, "Hub-copy", "backups"), true)
	h.commit("broken", 10)
	h.write("fail-start", "broken")
	requireHubText(t, h.operation("update", false), "previous build is running again")
	if strings.Contains(h.read("calls"), "sleep|1\n") {
		t.Fatal("waited for a retry after the worker had already failed")
	}
	requireHubFile(t, filepath.Join(h.state, "start-failed"), false)
	requireHubText(t, readHubFixture(t, current), "# build: new")
	for _, path := range []string{current, filepath.Join(h.state, "hub.pid"), filepath.Join(h.root, "holder")} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	writeFixture(t, h.buildFile("update-from.exe"), readHubFixture(t, filepath.Join(machine, "bin", "guildbotics")), 0700)
	h.operation("recover", true)
	requireHubText(t, readHubFixture(t, current), "# build: new")
	requireHubFile(t, h.buildFile("update-from.exe"), false)
	h.operation("auto-uninstall", true)
	h.operation("uninstall", true)
	for _, name := range []string{"task-hub", "task-update"} {
		requireHubFile(t, filepath.Join(h.root, name), false)
	}
	requireHubFile(t, filepath.Join(h.state, "task.env"), false)
}
