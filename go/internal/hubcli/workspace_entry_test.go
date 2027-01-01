package hubcli

import (
	"bytes"
	"encoding/json/v2"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server"
	"guildbotics/go/internal/server/ops/commands"
	"guildbotics/go/internal/workspace"
)

func TestWorkspaceUseChangesTheRunningHubForMemberCommands(t *testing.T) {
	t.Parallel()
	env := cliTestEnv(t)
	machine := filepath.Join(env.Home, "machine")
	env = env.With(base.HomeEnv, machine, base.UserHomeEnv(), env.Home)
	hub, err := server.Start(server.Options{
		Data: filepath.Join(machine, "data"), IdentityRoot: filepath.Join(machine, "identity"),
		Port: freePort(t), Language: "en", MachineName: "test-hub", Commands: &commands.Runner{Home: env.Home},
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		held, err := hub.Serve()
		held.Release()
		done <- err
	}()
	defer func() {
		hub.Stop(true)
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	root := realTempDir(t)
	for _, args := range [][]string{{"workspace", "use", root}, {"member", "help"}} {
		if out, err := basetest.Command(t, "guildbotics", env, args...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %v %s", args, err, out)
		}
	}
}

func TestWorkspaceCLISelectsAndReportsWithoutReadingBrokenGrants(t *testing.T) {
	t.Parallel()
	env := cliTestEnv(t).With("LANGUAGE", "en")
	root, err := base.Canonicalize(env.Home)
	if err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(root, ".guildbotics", "data")
	env = env.With("HOME", root, "GUILDBOTICS_HOME", filepath.Dir(data))
	run := func(ok bool, args ...string) string {
		t.Helper()
		out, err := basetest.Command(t, "guildbotics", env, append([]string{"workspace"}, args...)...).CombinedOutput()
		if (err == nil) != ok {
			t.Fatalf("%v: %v %s", args, err, out)
		}
		return string(out)
	}
	if got := run(true, "status", "--format", "json"); !strings.Contains(got, `"configured":false`) {
		t.Fatalf("status %s", got)
	}
	if got := run(false, "current"); !strings.Contains(got, "No active GuildBotics workspace is configured.") {
		t.Fatalf("current %s", got)
	}
	if _, err := os.Stat(data); !os.IsNotExist(err) {
		t.Fatal("read-only commands touched machine data")
	}
	for _, scope := range []string{"config/intelligences", "local"} {
		project := filepath.Join(root, strings.ReplaceAll(scope, "/", "-"))
		writeFixture(t, filepath.Join(project, ".guildbotics", scope, "cli_agent_filesystem_grants.yml"), "documents: [", 0o600)
		used := run(true, "use", "--format", "json", project)
		if _, found, err := workspace.ReadWorkspaceIdentity(project); err != nil || !found {
			t.Fatalf("identity after offline selection: found=%v err=%v", found, err)
		}
		current := run(true, "current", "--format", "json")
		var selected map[string]any
		if err := json.Unmarshal([]byte(used), &selected); err != nil || selected["workspace"] != project || selected["workspace_exists"] != true {
			t.Fatalf("use: %s %v", used, err)
		}
		var active map[string]any
		if err := json.Unmarshal([]byte(current), &active); err != nil || active["workspace"] != selected["workspace"] {
			t.Fatalf("current: %s %v", current, err)
		}
		for _, field := range []string{"workspace", "config_dir", "state_file"} {
			if got := run(true, "current"); !strings.Contains(got, selected[field].(string)) {
				t.Errorf("missing %s: %s", field, got)
			}
		}
	}
}

func TestWorkspaceCLIRegistersADirectoryOnceInAnyCase(t *testing.T) {
	t.Parallel()
	root := realTempDir(t)
	named, other := filepath.Join(root, "Work"), filepath.Join(root, "work")
	if err := os.Mkdir(named, 0o700); err != nil {
		t.Fatal(err)
	}
	want := []string{named}
	if _, err := os.Stat(other); os.IsNotExist(err) {
		// Linux tells the cases apart: these are two workspaces.
		if err := os.Mkdir(other, 0o700); err != nil {
			t.Fatal(err)
		}
		want = []string{other, named}
	}
	check := func(machine, identity, other, named string, want []string) {
		t.Helper()
		// The shared settings are in the workspace, named in the other case.
		env := cliTestEnv(t).With("LANGUAGE", "en", base.HomeEnv, filepath.Join(root, machine), base.IdentityRootEnv, identity)
		for _, path := range []string{other, named} {
			if out, err := basetest.Command(t, "guildbotics", env, "workspace", "use", path).CombinedOutput(); err != nil {
				t.Fatalf("use %s: %v %s", path, err, out)
			}
		}
		data := filepath.Join(root, machine, "data")
		if got, err := workspace.Registered(data); err != nil || !slices.Equal(got, want) {
			t.Errorf("registered %v: %v", got, err)
		}
		if got, err := workspace.ReadActive(data); err != nil || got != want[len(want)-1] {
			t.Errorf("selected %q: %v", got, err)
		}
	}
	check("machine", other, other, named, want)
	if runtime.GOOS == "windows" {
		// As in a network share's name, the disk does not tell this drive's case.
		// Only the first use of a directory locks it, to write its identity.
		named, other := filepath.Join(root, "Long"), filepath.Join(root, "long")
		if err := os.Mkdir(named, 0o700); err != nil {
			t.Fatal(err)
		}
		check("long", `\\?\`+named, `\\?\`+respelled(other), `\\?\`+named, []string{`\\?\` + respelled(named)})
	}
}

// Registrations an earlier version made of one directory in two cases, each
// assigned to a workspace of Branvil, upgrade and move to another Hub. Linux
// tells the cases apart, so they are two directories there.
func TestBothCasesOfADirectoryMoveToAnotherHub(t *testing.T) {
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	join := filepath.Join
	tmp := realTempDir(t)
	from, to, archive := join(tmp, "from"), join(tmp, "to"), join(tmp, "archive")
	roots := []string{join(from, "Project"), join(from, "project")}
	t.Setenv(protocol.PortEnv, strconv.Itoa(freePort(t)))
	t.Setenv("LANGUAGE", "en")
	keys := map[string]*relocationKeys{from: {}, to: {}}
	run := func(home string, args ...string) string {
		t.Helper()
		t.Setenv(base.HomeEnv, home)
		t.Setenv(base.IdentityRootEnv, join(home, "identity"))
		t.Setenv("GUILDBOTICS_CODE_HOST_DATA_DIR", join(home, "data", "code-host"))
		var out bytes.Buffer
		if code := runCLI(append([]string{"server", "hub-data"}, args...), &out, &out, func(string, string) config.Keychain { return keys[home] }); code != 0 {
			t.Fatalf("%v returned %d: %s", args, code, out.String())
		}
		return strings.TrimSpace(out.String())
	}
	names := func(home string, roots []string) []string {
		t.Helper()
		cfg, err := branvil.LoadConfig("", join(home, "data", "code-host"))
		must(err)
		git, err := exec.LookPath("git")
		must(err)
		svc, err := branvil.Open(t.Context(), cfg, &branvil.MemoryVault{}, "http://localhost", git)
		must(err)
		defer svc.Close()
		var names []string
		for i, root := range roots {
			if home == from {
				must(svc.RegisterExecutionRoot(root, "Example"+strconv.Itoa(i)))
			}
			name, err := svc.AgentWorkspace(root)
			must(err)
			names = append(names, name)
		}
		return names
	}
	for home, key := range keys {
		must(config.DeviceKey{MachineRoot: home, Keychain: key}.Ensure())
	}
	for _, root := range append([]string{join(from, "identity")}, roots...) {
		must(os.MkdirAll(join(root, ".guildbotics"), 0o700))
	}
	assigned := names(from, roots)
	must(workspace.WriteActive(join(from, "data"), roots[1]))
	registry, err := base.CompactJSON([]any{roots[0], roots[1]})
	must(err)
	writeFixture(t, join(from, "data", "workspaces.json"), registry, 0o600)

	run(from, "upgrade") // locks every workspace at once
	run(from, "export", "--peer", run(to, "transfer-key"), "--to", archive)
	run(to, "import", "--peer", run(from, "transfer-key"), "--from", archive)
	moved := []string{join(to, "workspaces", "1"), join(to, "workspaces", "2")}
	if got := names(to, moved); !slices.Equal(got, assigned) {
		t.Errorf("assigned to %v, not %v", got, assigned)
	}
	if got, err := workspace.ReadActive(join(to, "data")); err != nil || got != moved[1] {
		t.Errorf("selected %q: %v", got, err)
	}
}

func TestWorkspaceCLIReportsRegistryDamage(t *testing.T) {
	t.Parallel()
	env := cliTestEnv(t).With("LANGUAGE", "en")
	root, err := base.Canonicalize(env.Home)
	if err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(root, ".guildbotics", "data")
	env = env.With("HOME", root, "GUILDBOTICS_HOME", filepath.Dir(data))
	allowed := filepath.Join(root, "workspace")
	if err := os.Mkdir(allowed, 0o700); err != nil {
		t.Fatal(err)
	}
	registry := filepath.Join(data, "workspaces.json")
	for _, content := range []string{"{", `{"a":1}`, "[1]", `["/bad/../path"]`} {
		writeFixture(t, registry, content, 0o600)
		out, err := basetest.Command(t, "guildbotics", env, "workspace", "use", allowed).CombinedOutput()
		if err == nil || !bytes.Contains(out, []byte(registry)) || !bytes.Contains(out, []byte("Repair this file")) {
			t.Fatalf("registry %q: %v %s", content, err, out)
		}
		if raw, err := os.ReadFile(registry); err != nil || string(raw) != content {
			t.Fatalf("registry modified: %q %v", raw, err)
		}
	}
}

func TestDiagnosticsCLIShowsRunsOfAnEarlierHubAsInterrupted(t *testing.T) {
	t.Parallel()
	env := cliTestEnv(t).With("LANGUAGE", "en")
	root := filepath.Join(env.Home, "workspace")
	// The first Hub is killed, so its session and run have no end. The
	// second starts after it and is still running its own.
	for _, id := range []string{"killed", "current"} {
		store := observability.NewRecorder(slog.New(slog.DiscardHandler)).Diagnostics(root)
		if err := store.StartSystemSession(id); err != nil {
			t.Fatal(err)
		}
		store.Record(map[string]any{"kind": "event", "type": "command.started", "trace_id": id, "source": "manual",
			"command": "ask", "timestamp": "2026-12-31T10:00:00Z"})
	}
	for id, want := range map[string]string{"killed": "interrupted", "current": "running"} {
		for _, args := range [][]string{{"traces", "--source", "manual", "--query", id}, {"trace", id}} {
			out, err := basetest.Command(t, "guildbotics", env, append(append([]string{"diagnostics"}, args...), "--workspace", root)...).CombinedOutput()
			if err != nil || !strings.Contains(string(out), `"status":"`+want+`"`) {
				t.Errorf("%v: %v %s", args, err, out)
			}
		}
	}
}

func TestDiagnosticsCLIReadsStoppedWorkspaceAndFiltersTheTranscript(t *testing.T) {
	t.Parallel()
	env := cliTestEnv(t).With("LANGUAGE", "en", "GUILDBOTICS_WORKSPACE_ROOT", "/unselected")
	root := filepath.Join(env.Home, "workspace")
	storage := filepath.Join(root, ".guildbotics", "local", "run")
	index := filepath.Join(storage, "diagnostics.jsonl")
	transcript := filepath.Join(storage, "sessions", "trace-bad.jsonl")
	indexText := strings.Join([]string{
		`{"kind":"event","type":"command.finished","trace_id":"trace-ok","span_id":"span-1","source":"routine","person_id":"test-agent","command":"reports/weekly","attributes":{},"payload":{},"timestamp":"2026-07-20T10:00:00+09:00"}`,
		`{"kind":"event","type":"command.failed","trace_id":"trace-bad","span_id":"span-1","source":"routine","person_id":"test-agent","command":"git/push","attributes":{"fixture":"yes"},"payload":{},"timestamp":"2026-07-21T10:00:00+09:00"}`,
		`{"kind":"event","type":"command.finished","trace_id":"trace-assist","span_id":"span-1","source":"manual","person_id":"test-agent","command":"troubleshoot:trace-bad","attributes":{},"payload":{},"timestamp":"2026-07-22T10:00:00+09:00"}`,
	}, "\n") + "\n"
	transcriptText := strings.Join([]string{
		`{"kind":"event","type":"command.started","trace_id":"trace-bad","span_id":"span-1","source":"routine","person_id":"test-agent","command":"git/push","attributes":{},"payload":{},"timestamp":"2026-07-21T10:00:00+09:00"}`,
		`{"trace_id":"trace-bad","kind":"log","level":"error","message":"gh: authentication required for \"test-agent\"","timestamp":"2026-07-21T10:02:00+09:00"}`,
		`{"trace_id":"trace-bad","kind":"io","type":"cli_agent.response","payload":{"stderr":"fatal: could not read Username"}}`,
	}, "\n") + "\n"
	writeFixture(t, index, indexText, 0o600)
	writeFixture(t, transcript, transcriptText, 0o600)
	run := func(ok bool, args ...string) string {
		t.Helper()
		out, err := basetest.Command(t, "guildbotics", env, append(append([]string{"diagnostics"}, args...), "--workspace", root)...).CombinedOutput()
		if (err == nil) != ok {
			t.Fatalf("%v: %v %s", args, err, out)
		}
		return string(out)
	}
	type row struct {
		ID     string `json:"trace_id"`
		Status string `json:"status"`
	}
	for _, test := range []struct {
		args []string
		want []string
	}{
		{[]string{"traces"}, []string{"trace-bad", "trace-ok"}},
		{[]string{"traces", "--limit", "1"}, []string{"trace-bad"}},
		{[]string{"traces", "--include-assistant"}, []string{"trace-assist", "trace-bad", "trace-ok"}},
		{[]string{"traces", "--source", "nothing"}, nil},
		{[]string{"traces", "--query", "authentication required"}, []string{"trace-bad"}},
		{[]string{"traces", "--query", "\"test-agent\""}, []string{"trace-bad"}},
		{[]string{"traces", "--query", "could not read Username"}, []string{"trace-bad"}},
		{[]string{"traces", "--query", "reports/weekly"}, []string{"trace-ok"}},
		{[]string{"traces", "--query", "10:02:00"}, nil},
		{[]string{"traces", "--attr-key", "fixture", "--attr-value", "yes"}, []string{"trace-bad"}},
	} {
		raw := run(true, test.args...)
		var found struct {
			Traces []row `json:"traces"`
		}
		if err := json.Unmarshal([]byte(raw), &found); err != nil || len(found.Traces) != len(test.want) {
			t.Fatalf("%v: %s %v", test.args, raw, err)
		}
		for i, row := range found.Traces {
			if row.ID != test.want[i] || row.ID == "trace-bad" && row.Status != "failed" {
				t.Errorf("%v: %v", test.args, found.Traces)
			}
		}
	}
	if got := run(true, "trace", "trace-bad", "--kind", "log", "--level", "ERROR"); !strings.Contains(got, `"record_count":1`) ||
		!strings.Contains(got, "authentication required") || strings.Contains(got, "could not read Username") {
		t.Errorf("trace %s", got)
	}
	if got := run(true, "trace", "trace-bad", "--kind", "io", "--format", "markdown"); !strings.Contains(got, "## records (1)") ||
		!strings.Contains(got, "could not read Username") {
		t.Errorf("markdown %s", got)
	}
	run(false, "traces", "--limit", "0")
	for path, expected := range map[string]string{index: indexText, transcript: transcriptText} {
		if raw, err := os.ReadFile(path); err != nil || string(raw) != expected {
			t.Errorf("diagnostics modified %s: %v", path, err)
		}
	}
}
