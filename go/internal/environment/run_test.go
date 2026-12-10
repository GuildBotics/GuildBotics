package environment_test

import (
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/envtest"
	"guildbotics/go/internal/vm"
	"guildbotics/go/internal/wire"
)

// fixture is a workspace whose current snapshot is built, and a read-only
// command of the package the repository ships.
func fixture(t *testing.T) (environment.Host, environment.Command, string) {
	t.Helper()
	pkg, err := filepath.Abs("../../../guildbotics")
	if err != nil {
		t.Fatal(err)
	}
	normalize := func(path string) string {
		normalized, err := base.NormalizePath(path, "")
		if err != nil {
			t.Fatal(err)
		}
		return normalized
	}
	workspace, identities := normalize(t.TempDir()), normalize(t.TempDir())
	recipe, err := environment.LoadRecipe(filepath.Join(pkg, "templates"))
	if err != nil {
		t.Fatal(err)
	}
	snapshot := filepath.Join(environment.SnapshotsDir(workspace), recipe.Name(""))
	config := filepath.Join(workspace, ".guildbotics", "config")
	for _, dir := range []string{snapshot, config, filepath.Join(identities, ".guildbotics", "config", "team", "members")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	host := environment.Host{Data: t.TempDir(), Package: pkg, IdentityRoot: identities}
	return host, environment.Command{
		Workspace: workspace, ConfigDir: config, Name: "functions/get_os_ui_language",
		Path: filepath.Join(pkg, "templates", "commands", "functions", "get_os_ui_language.py"),
		Args: []string{}, Cwd: workspace, Access: wire.CommandAccess{ReadOnly: true},
		PersonID: "fixture-member", RunID: "run-1", TraceID: "trace-1",
		Resolved: wire.ResolvedGuestJson{Language: "ja"}, Language: "ja", TimeZone: "Asia/Tokyo", LogLevel: "INFO",
		Network:   vm.Network{Nameservers: []string{"192.0.2.53"}},
		MemoryMiB: 4096, CPUs: 2,
		Window: environment.Window{URL: "http://host.microsandbox.internal:4567/host", Token: "stand-in", Port: 4567},
	}, snapshot
}

func TestAReadOnlyCommandRunsInItsOwnMicroVMWithOnlyWhatItIsGiven(t *testing.T) {
	t.Parallel()
	host, command, snapshot := fixture(t)
	var resolvedHost string
	reply, err := environment.Run(t.Context(), envtest.Guest(func(_ context.Context, entry environment.Entry) (wire.CommandReplyJson, error) {
		request, err := envtest.Request(entry)
		if err != nil {
			t.Fatal(err)
		}
		if request.Name != command.Name || request.Cwd != command.Workspace || request.Invocation != nil ||
			request.Path != environment.CodeRoot+"/templates/commands/functions/get_os_ui_language.py" {
			t.Errorf("request %+v", request)
		}
		env := entry.Process.Env
		if env["HOME"] != environment.GuestHome || env["LANGUAGE"] != "ja" || env["TZ"] != "Asia/Tokyo" ||
			env["GUILDBOTICS_HOST_TOKEN"] != "stand-in" || env["GUILDBOTICS_HOST_URL"] != command.Window.URL ||
			env["GUILDBOTICS_CONFIG_DIR"] != command.ConfigDir {
			t.Errorf("env %v", env)
		}
		if _, inherited := env["PATH"]; inherited {
			t.Error("the host's environment reached the guest")
		}
		if !slices.Equal(entry.Process.Argv, environment.EntryArgv) || entry.Process.Cwd != command.Workspace {
			t.Errorf("process %v in %s", entry.Process.Argv, entry.Process.Cwd)
		}
		facts, err := envtest.Facts(entry)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]vm.Mount{
			environment.CodeRoot:        {Guest: environment.CodeRoot, Host: host.Package, Readonly: true},
			command.Workspace:           {Guest: command.Workspace},
			command.ConfigDir:           {Guest: command.ConfigDir, Host: command.ConfigDir, Readonly: true},
			"/run/guildbotics/resolved": {Guest: "/run/guildbotics/resolved", Readonly: true},
		}
		identities := filepath.Join(host.IdentityRoot, ".guildbotics", "config", "team", "members")
		want[identities] = vm.Mount{Guest: identities, Host: identities, Readonly: true}
		for _, mount := range entry.Boot.Mounts {
			if mount.Guest == "/run/guildbotics/resolved" {
				resolvedHost, mount.Host = mount.Host, ""
			}
			if want[mount.Guest] != mount || facts.Mounts[mount.Guest] != (mount.Guest == command.Workspace) {
				t.Errorf("mount %+v, open %v", mount, facts.Mounts[mount.Guest])
			}
		}
		if len(entry.Boot.Mounts) != len(want) || facts.PersonID != "fixture-member" || len(facts.Inspected) != 0 {
			t.Errorf("mounts %+v, facts %+v", entry.Boot.Mounts, facts)
		}
		data, err := os.ReadFile(filepath.Join(resolvedHost, "resolved.json"))
		if want, _ := json.Marshal(command.Resolved); err != nil || string(data) != string(want) {
			t.Errorf("resolved %s %v", data, err)
		}
		if entry.Boot.Snapshot != snapshot || !slices.Equal(entry.Boot.Network.HostPorts, []uint16{4567}) {
			t.Errorf("boot %+v", entry.Boot)
		}
		return wire.CommandReplyJson{TextOutput: "ja"}, nil
	}), host, command)
	if err != nil || reply.TextOutput != "ja" {
		t.Errorf("%+v %v", reply, err)
	}
	if _, err := os.Stat(resolvedHost); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the resolved guest outlived the run: %v", err)
	}
}

func TestACommandWithoutTheCurrentSnapshotDoesNotStart(t *testing.T) {
	t.Parallel()
	host, command, snapshot := fixture(t)
	if err := os.Remove(snapshot); err != nil {
		t.Fatal(err)
	}
	_, err := environment.Run(t.Context(), envtest.Guest(func(context.Context, environment.Entry) (wire.CommandReplyJson, error) {
		t.Error("the guest started without a snapshot")
		return wire.CommandReplyJson{}, nil
	}), host, command)
	if failure, ok := errors.AsType[*vm.Failure](err); !ok ||
		failure.Key != "intelligences.agent_environment.snapshot.missing" {
		t.Errorf("%v", err)
	}
}
