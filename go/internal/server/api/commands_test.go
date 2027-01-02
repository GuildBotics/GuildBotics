package api_test

import (
	"context"
	"encoding/json/v2"
	"errors"

	"maps"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/choicetest"
	"guildbotics/go/internal/environment/envtest"
	"guildbotics/go/internal/loopbackauth"
	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/servertest"
	"guildbotics/go/internal/vm"
	"guildbotics/go/internal/wire"
	"guildbotics/go/internal/workspace"
)

const (
	member  = "fixture-member"
	probe   = "functions/get_os_ui_language"
	runPath = api.Prefix + "/commands/run"
)

// runFixture is a server whose workspace has a team of one member, a
// built snapshot, and guest as its microVM; and the workspace's ID.
func runFixture(t *testing.T, guest envtest.Guest) (*servertest.Fixture, string) {
	t.Helper()
	if guest == nil {
		return runFixtureGuest(t, nil)
	}
	return runFixtureGuest(t, guest)
}

func runFixtureGuest(t *testing.T, guest environment.Guest) (*servertest.Fixture, string) {
	t.Helper()
	pkg := must(filepath.Abs("../../../../guildbotics"))
	return runFixtureIn(t, servertest.New(t, servertest.Options{Guest: guest, Package: pkg}), pkg)
}

// runFixtureIn is f with runFixture's workspace, its runs using the Python
// package pkg.
func runFixtureIn(t *testing.T, f *servertest.Fixture, pkg string) (*servertest.Fixture, string) {
	t.Helper()
	dir, identity := f.Workspace(), filepath.Join(f.Root, "identity")
	// The member's tool is the default one, chosen for every use.
	choicetest.Choose(t, f.Data(), pkg, "codex", "fixture-runner", "other-runner", "third-runner")
	recipe := choicetest.Recipe(t, f.Data(), pkg)
	files := map[string]string{
		filepath.Join(dir, ".guildbotics", "config", "team", "project.yml"):                          "name: Fixture\nlanguage: ja-JP\n",
		filepath.Join(dir, ".guildbotics", "config", "team", "members", member, "member.yml"):        "is_active: yes\n",
		filepath.Join(identity, ".guildbotics", "config", "team", "members", member, "identity.yml"): "person_id: " + member + "\nname: Fixture Member\nperson_type: agent\nspeaking_style: calm\n",
	}
	for path, text := range files {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(environment.SnapshotsDir(dir), recipe.Name("")), 0o700); err != nil {
		t.Fatal(err)
	}
	id := must(workspace.EnsureWorkspaceIdentity(identity, dir, time.Unix(1_800_000_000, 0)))
	return f, id.WorkspaceID
}

// traceTypes are the types of the records of the trace id, in order.
func traceTypes(t *testing.T, f *servertest.Fixture, id string) []string {
	t.Helper()
	text, err := os.ReadFile(filepath.Join(f.Workspace(), ".guildbotics", "local", "run", "sessions", id+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var types []string
	for line := range strings.Lines(string(text)) {
		var record struct {
			Type     string `json:"type"`
			PersonID string `json:"person_id"`
			Command  string `json:"command"`
			Source   string `json:"source"`
			Attrs    struct {
				Entry string `json:"run.entry"`
			} `json:"attributes"`
		}
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		if record.PersonID != member || record.Command != probe || record.Source != "manual" || record.Attrs.Entry != "command" {
			t.Errorf("record %s", line)
		}
		types = append(types, record.Type)
	}
	return types
}

// The owner runs a built-in command from the browser session the entry
// link opened: its member's environment is given the request, the facts and
// the member it runs as, and the run answers the command's output, with its
// start and end in the run's trace.
func TestAnOwnerRunsACommandInItsOwnEnvironmentAndReadsItsOutput(t *testing.T) {
	t.Parallel()
	var given environment.Entry
	var resolved map[string]any
	f, workspaceID := runFixture(t, func(_ context.Context, entry environment.Entry) (wire.CommandReplyJson, error) {
		given = entry
		// The resolved guest is there while the run lasts.
		for _, mount := range entry.Boot.Mounts {
			if mount.Guest == "/run/guildbotics/resolved" {
				if err := json.Unmarshal(must(os.ReadFile(filepath.Join(mount.Host, "resolved.json"))), &resolved); err != nil {
					t.Error(err)
				}
			}
		}
		return wire.CommandReplyJson{TextOutput: "ja_JP"}, nil
	})
	cookie, csrf := sessionOf(t, f)
	response := f.Do(t, f.Request(t, "POST", runPath, map[string]any{
		"command": probe, "args": []string{"--plain"}, "message": "piped", "expected_workspace": workspaceID,
	}, "Cookie", cookie, loopbackauth.CSRFHeader, csrf))
	body := response.JSON(t)
	traceID, _ := body["trace_id"].(string)
	if response.Status != http.StatusOK || body["output"] != "ja_JP" || len(traceID) != 32 || len(body) != 2 {
		t.Fatalf("%d %s", response.Status, response.Body)
	}
	request := must(envtest.Request(given))
	cwd := must(environment.GuestPath(must(base.NormalizePath(filepath.Join(f.Data(), "run", "empty"), ""))))
	if request.Name != probe || request.Path != environment.CodeRoot+"/templates/commands/functions/get_os_ui_language.py" ||
		request.Cwd != cwd || !slices.Equal(request.Args, []string{"--plain"}) || request.Pipe != "piped" {
		t.Errorf("request %+v", request)
	}
	facts := must(envtest.Facts(given))
	if facts.PersonID != member || facts.RunID != traceID || facts.TraceID != traceID || facts.WorkKind != "manual" ||
		facts.WorkIdentity != traceID || !facts.Access.ReadOnly {
		t.Errorf("facts %+v", facts)
	}
	env := given.Process.Env
	if env["LANGUAGE"] != servertest.HostLanguage || env["TZ"] != servertest.HostTimeZone || env["LOG_LEVEL"] != "INFO" ||
		!strings.HasPrefix(env["GUILDBOTICS_HOST_URL"], "http://") || env["GUILDBOTICS_HOST_TOKEN"] == "" {
		t.Errorf("env %v", env)
	}
	// A read-only command's builds stay on the microVM's own disk.
	for _, name := range []string{"GOCACHE", "GOPATH"} {
		if place, told := env[name]; told {
			t.Errorf("a read-only command builds in %s=%s", name, place)
		}
	}
	// Every command the member may run is at its path in the microVM.
	commands, _ := resolved["commands"].(map[string]any)
	for name, path := range commands {
		if path, _ := path.(string); !strings.HasPrefix(path, environment.CodeRoot+"/templates/commands/") {
			t.Errorf("command %s at %s", name, path)
		}
	}
	got := must(json.Marshal(map[string]any{
		"language": resolved["language"], "member": resolved["member"], "commands": map[string]any{probe: commands[probe]},
	}, json.Deterministic(true)))
	want := `{"commands":{"functions/get_os_ui_language":"` + environment.CodeRoot + `/templates/commands/functions/get_os_ui_language.py"},` +
		`"language":"ja","member":{"is_active":true,"name":"Fixture Member","person_id":"fixture-member","person_type":"agent","speaking_style":"calm"}}`
	if string(got) != want {
		t.Errorf("resolved %s", got)
	}
	// The member's clone is at its path in the microVM too, also on Windows.
	clone := must(environment.GuestPath(filepath.Join(f.Workspace(), ".guildbotics", "local", "clones", member)))
	if clones, _ := resolved["clone_paths"].(map[string]any); len(clones) != 1 || clones[member] != clone {
		t.Errorf("clones %v, want %s", clones, clone)
	}
	if types := traceTypes(t, f, traceID); !slices.Equal(types, []string{"command.started", "command.resources", "command.output", "command.finished"}) {
		t.Errorf("trace %v", types)
	}
}

// A command that inspects the workspace is given, to read only, the run's copy
// of the configuration, the members' identities and the diagnostics, and is
// told where they are.
func TestAnInspectingCommandIsToldWhereToLook(t *testing.T) {
	t.Parallel()
	var given environment.Entry
	f, _ := runFixture(t, func(_ context.Context, entry environment.Entry) (wire.CommandReplyJson, error) {
		given = entry
		return wire.CommandReplyJson{}, nil
	})
	replaceFixtureFile(t, configPath(f, "commands/look.md"), "---\nbrain: none\nread_only: true\ninspects: [diagnostics, config]\n---\nLook.\n")
	// The device's debug settings reach the command as Python names them.
	replaceFixtureFile(t, filepath.Join(f.Workspace(), ".guildbotics", "local", "debug.env"), "LOG_LEVEL=TRACE\nAGNO_DEBUG=true\n")
	if response := f.Call(t, "POST", runPath, map[string]any{"command": "look"}); response.Status != http.StatusOK {
		t.Fatalf("%d %s", response.Status, response.Body)
	}
	workspace := must(base.NormalizePath(f.Workspace(), ""))
	identities := must(base.NormalizePath(filepath.Join(f.Root, "identity", ".guildbotics", "config", "team", "members"), ""))
	configuration, diagnostics := filepath.Join(workspace, ".guildbotics", "config"), filepath.Join(workspace, ".guildbotics", "local", "run")
	facts, request := must(envtest.Facts(given)), must(envtest.Request(given))
	want := wire.CommandFactsJsonInspected{"templates": environment.CodeRoot + "/templates"}
	for name, path := range map[string]string{"config": configuration, "identities": identities, "diagnostics": diagnostics} {
		at := must(environment.GuestPath(path))
		want[name] = at
		i := slices.IndexFunc(given.Boot.Mounts, func(m vm.Mount) bool { return m.Guest == at })
		if i < 0 {
			t.Errorf("%s is not mounted at %s", name, at)
			continue
		}
		if mount := given.Boot.Mounts[i]; !mount.Readonly || facts.Mounts[at] || (mount.Host == path) == (name == "config") {
			t.Errorf("%s is mounted as %+v, open %v", name, mount, facts.Mounts[at])
		}
	}
	if !maps.Equal(facts.Inspected, want) {
		t.Errorf("inspected %v, want %v", facts.Inspected, want)
	}
	if at := must(environment.GuestPath(filepath.Join(configuration, "commands", "look.md"))); request.Path != at {
		t.Errorf("the command is at %s, not %s", request.Path, at)
	}
	if env := given.Process.Env; env["LOG_LEVEL"] != "DEBUG" || env["AGNO_DEBUG"] != "true" {
		t.Errorf("LOG_LEVEL %s, AGNO_DEBUG %s", env["LOG_LEVEL"], env["AGNO_DEBUG"])
	}
}

// A writable command's builds keep their results for the member's later
// commands, on a disk no other member's or workspace's commands have.
func TestEachMembersWritableCommandsKeepABuildCacheOfTheirOwn(t *testing.T) {
	t.Parallel()
	var given environment.Entry
	guest := func(_ context.Context, entry environment.Entry) (wire.CommandReplyJson, error) {
		given = entry
		return wire.CommandReplyJson{}, nil
	}
	f, _ := runFixture(t, guest)
	elsewhere, _ := runFixture(t, guest)
	addAgent(t, f, helper, "Helper", true)
	cache := func(f *servertest.Fixture, person string) string {
		t.Helper()
		replaceFixtureFile(t, configPath(f, "commands/write.md"), "---\nbrain: none\n---\n")
		if response := f.Call(t, "POST", runPath, map[string]any{"command": "write", "person": person}); response.Status != http.StatusOK {
			t.Fatalf("%d %s", response.Status, response.Body)
		}
		env := given.Process.Env
		i := slices.IndexFunc(given.Boot.Mounts, func(m vm.Mount) bool { return m.Guest == env["GOCACHE"] })
		if i < 0 || !strings.HasPrefix(env["GOPATH"], env["GOCACHE"]+"/") {
			t.Fatalf("no build cache at %q, GOPATH %q: %+v", env["GOCACHE"], env["GOPATH"], given.Boot.Mounts)
		}
		mount := given.Boot.Mounts[i]
		if mount.Folder == "" || mount.Host != "" || mount.Readonly {
			t.Errorf("the build cache %+v", mount)
		}
		// GuildBotics attaches it for the builds; work does not happen there.
		if open, told := must(envtest.Facts(given)).Mounts[mount.Guest]; !told || open {
			t.Errorf("the build cache is told %v, open %v", told, open)
		}
		return mount.Folder
	}
	first := cache(f, member)
	if again, other := cache(f, member), cache(f, helper); again != first || other == first {
		t.Errorf("the members build in %s, then %s, and %s", first, again, other)
	}
	if other := cache(elsewhere, member); other == first {
		t.Errorf("the member builds in %s in both workspaces", other)
	}
}

// A definition that is a link, or a member's commands as a whole, runs neither
// what it leads to nor the next one in the order: the run says which link to
// replace.
func TestARunReadsNoDefinitionThroughALink(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the links are Unix ones")
	}
	ran := false
	f, _ := runFixture(t, func(context.Context, environment.Entry) (wire.CommandReplyJson, error) {
		ran = true
		return wire.CommandReplyJson{TextOutput: "done"}, nil
	})
	configuration := filepath.Join(f.Workspace(), ".guildbotics", "config")
	outside := filepath.Join(f.Root, "outside")
	for path, text := range map[string]string{
		filepath.Join(outside, "taken.md"):                    "---\nbrain: none\nread_only: false\n---\nOutside.\n",
		filepath.Join(configuration, "commands", "shared.md"): "---\nbrain: none\nread_only: true\n---\nShared.\n",
	} {
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(text), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	own := filepath.Join(configuration, "team", "members", member, "commands")
	for _, link := range []string{
		filepath.Join(own, "shared.md"), filepath.Join(own, "only.md"), filepath.Join(own, filepath.FromSlash(probe)+".py"),
	} {
		if err := errors.Join(os.MkdirAll(filepath.Dir(link), 0o700), os.Symlink(filepath.Join(outside, "taken.md"), link)); err != nil {
			t.Fatal(err)
		}
	}
	refuses := func(command, link string) {
		t.Helper()
		response := f.Call(t, "POST", runPath, map[string]any{"command": command})
		if response.Status != http.StatusBadRequest || response.JSON(t)["code"] != "command_error" || !strings.Contains(string(response.Body), link) {
			t.Errorf("%s: %d %s", command, response.Status, response.Body)
		}
	}
	for _, command := range []string{"shared", "only", probe} {
		refuses(command, filepath.Join(own, filepath.FromSlash(command)))
	}
	if err := errors.Join(os.RemoveAll(own), os.Symlink(outside, own)); err != nil {
		t.Fatal(err)
	}
	refuses("shared", own)
	if ran {
		t.Error("a command ran beside a link")
	}
}

// A run that ends without succeeding answers how: a command's own failure
// in its words, a defect without them, a cancelled run as cancelled; each
// with the end its trace records.
func TestARunThatFailsAnswersHowItEnded(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		reply  func(ctx context.Context) (wire.CommandReplyJson, error)
		status int
		body   string
		ended  string
	}{
		// What a failed command said is recorded too.
		{"command", func(context.Context) (wire.CommandReplyJson, error) {
			return wire.CommandReplyJson{TextOutput: "said", Failure: &wire.CommandReplyJsonFailure{Command: true, Type: "ValueError", Message: "No language."}}, nil
		}, http.StatusBadRequest, `{"code":"command_error","context":{"trace_id":"ID"},"message":"No language."}`, "CommandError"},
		{"empty command error", func(context.Context) (wire.CommandReplyJson, error) {
			return wire.CommandReplyJson{Failure: &wire.CommandReplyJsonFailure{Command: true, Type: "CommandError"}}, nil
		}, http.StatusBadRequest, `{"code":"command_error","context":{"trace_id":"ID"},"message":"コマンドを実行できませんでした。"}`, "CommandError"},
		{"runtime", func(context.Context) (wire.CommandReplyJson, error) {
			return wire.CommandReplyJson{}, &vm.Failure{Key: "intelligences.agent_environment.runtime.start_failed",
				Params: []string{"memory_mib", "4096", "cpus", "2"}, Cause: errors.New("secret details"), Runtime: true}
		}, http.StatusInternalServerError, `{"code":"internal_error","context":{"error_type":"AgentRuntimeError"},"message":"` + base.T("ja", "app_api.errors.unexpected_error") + `"}`, "AgentRuntimeError"},
		{"defect", func(context.Context) (wire.CommandReplyJson, error) {
			return wire.CommandReplyJson{}, errors.New("secret details")
		}, http.StatusInternalServerError, `{"code":"internal_error","context":{"error_type":"AgentRuntimeError"},"message":"` + base.T("ja", "app_api.errors.unexpected_error") + `"}`, "AgentRuntimeError"},
		{"environment", func(context.Context) (wire.CommandReplyJson, error) {
			return wire.CommandReplyJson{}, &vm.Failure{Key: "app_api.errors.command_cancelled"}
		}, http.StatusBadRequest, `{"code":"command_error","context":{"trace_id":"ID"},"message":"` + base.T("ja", "app_api.errors.command_cancelled") + `"}`, "CommandError"},
		// A file of the configuration the guest is told of is the person's
		// to fix, named.
		{"configuration", nil, http.StatusBadRequest,
			`{"code":"command_error","context":{"trace_id":"ID"},"message":"CONFIG: Invalid configuration YAML"}`, "CommandError"},
		{"cancelled", func(ctx context.Context) (wire.CommandReplyJson, error) {
			<-ctx.Done()
			return wire.CommandReplyJson{}, ctx.Err()
		}, http.StatusServiceUnavailable, `{"code":"command_cancelled","context":{"trace_id":"ID"},"message":"` + base.T("ja", "app_api.errors.command_cancelled") + `"}`, "CancelledError"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var f *servertest.Fixture
			f, _ = runFixture(t, func(ctx context.Context, _ environment.Entry) (wire.CommandReplyJson, error) {
				if c.name == "cancelled" {
					f.API.Work.Cancel()
				}
				return c.reply(ctx)
			})
			config := filepath.Join(f.Workspace(), ".guildbotics", "config")
			if c.reply == nil {
				if err := os.MkdirAll(filepath.Join(config, "intelligences"), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(config, "intelligences", "brain_mapping.yml"), []byte("["), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			response := f.Call(t, "POST", runPath, map[string]any{"command": probe}, "x-guildbotics-language", "ja")
			sessions, err := os.ReadDir(filepath.Join(f.Workspace(), ".guildbotics", "local", "run", "sessions"))
			if err != nil || len(sessions) != 1 {
				t.Fatalf("%d %s: %d traces, %v", response.Status, response.Body, len(sessions), err)
			}
			id := strings.TrimSuffix(sessions[0].Name(), ".jsonl")
			if response.Status != c.status || string(response.Body) != strings.NewReplacer("ID", id, "CONFIG", strings.Trim(string(must(json.Marshal(filepath.Join(config, "intelligences", "brain_mapping.yml")))), "\"")).Replace(c.body) {
				t.Errorf("%d %s", response.Status, response.Body)
			}
			text := string(must(os.ReadFile(filepath.Join(f.Workspace(), ".guildbotics", "local", "run", "sessions", sessions[0].Name()))))
			want := []string{"command.started"}
			if c.reply != nil {
				want = append(want, "command.resources")
			}
			if c.name == "command" {
				want = append(want, "command.output")
			}
			want = append(want, "command.failed")
			if types := traceTypes(t, f, id); !slices.Equal(types, want) ||
				!strings.Contains(text, `"error_type":"`+c.ended+`"`) || strings.Contains(text, "secret details") {
				t.Errorf("trace %s", text)
			}
		})
	}
}

// A run is refused before it starts: without credentials, for another
// workspace than the one selected, while the workspace switches, while the
// server stops, for what the client may not set, and under an ID no
// receipt of this server holds.
func TestARunIsRefusedBeforeItStarts(t *testing.T) {
	t.Parallel()
	f, _ := runFixture(t, func(context.Context, environment.Entry) (wire.CommandReplyJson, error) {
		t.Error("a refused run started")
		return wire.CommandReplyJson{}, nil
	})
	expect := func(name string, response servertest.Response, status int, code string) {
		t.Helper()
		if response.Status != status || response.JSON(t)["code"] != code {
			t.Errorf("%s: %d %s", name, response.Status, response.Body)
		}
	}
	run := map[string]any{"command": probe}
	expect("no credentials", f.Do(t, f.Request(t, "POST", runPath, run)), http.StatusUnauthorized, "unauthorized")
	expect("another workspace", f.Call(t, "POST", runPath, map[string]any{"command": probe, "expected_workspace": "another"}),
		http.StatusConflict, "command_workspace_changed")
	expect("set by the server", f.Call(t, "POST", runPath, map[string]any{"command": probe, "remote_copy": true}),
		http.StatusUnprocessableEntity, "validation_error")
	expect("no command", f.Call(t, "POST", runPath, map[string]any{"command": ""}), http.StatusUnprocessableEntity, "validation_error")
	expect("an ID of no receipt", f.Call(t, "POST", runPath, map[string]any{"command": probe, "request_id": "r"}),
		http.StatusNotFound, "command_result_missing")
	// Where it works is settled before its file is.
	expect("a relative directory", f.Call(t, "POST", runPath, map[string]any{"command": "functions/missing", "cwd": "work"}),
		http.StatusUnprocessableEntity, "validation_error")
	expect("an unknown command", f.Call(t, "POST", runPath, map[string]any{"command": "functions/missing"}), http.StatusBadRequest, "command_error")
	// A member's broken file is the person's to fix, named.
	participation := filepath.Join(f.Workspace(), ".guildbotics", "config", "team", "members", member, "member.yml")
	kept := must(os.ReadFile(participation))
	if err := os.WriteFile(participation, []byte("is_active: maybe\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	broken := f.Call(t, "POST", runPath, run)
	expect("a broken member file", broken, http.StatusBadRequest, "member_config_invalid")
	if body := broken.JSON(t); body["context"].(map[string]any)["path"] != participation ||
		body["message"] != participation+": is_active must be true or false" {
		t.Errorf("a broken member file: %s", broken.Body)
	}
	if err := os.WriteFile(participation, kept, 0o600); err != nil {
		t.Fatal(err)
	}
	release := f.API.Switch()
	expect("switching", f.Call(t, "POST", runPath, run), http.StatusConflict, "command_workspace_changing")
	release()
	// Once the server closed its work, a run admitted before starts none.
	f.API.Work.Close()
	expect("closed", f.Call(t, "POST", runPath, run), http.StatusServiceUnavailable, "server_stopping")
	f.API.Shutdown.Request(false)
	expect("stopping", f.Call(t, "POST", runPath, run), http.StatusServiceUnavailable, "server_stopping")
}
