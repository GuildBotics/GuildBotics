package environment_test

import (
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/envtest"
	"guildbotics/go/internal/vm"
	"guildbotics/go/internal/wire"
)

// fixture is a workspace, and a read-only
// command of the package the repository ships.
func fixture(t *testing.T) (environment.Host, environment.Command, environment.Session) {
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
	config := filepath.Join(workspace, ".guildbotics", "config")
	for _, dir := range []string{config, filepath.Join(identities, ".guildbotics", "config", "team", "members")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	host := environment.Host{Data: t.TempDir(), Home: normalize(t.TempDir()), Package: pkg, IdentityRoot: identities}
	copied, err := environment.CopyConfiguration(host, workspace)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = copied.Close() })
	return host, environment.Command{
		Workspace: workspace, Config: copied, Name: "functions/get_os_ui_language",
		Path: filepath.Join(pkg, "templates", "commands", "functions", "get_os_ui_language.py"),
		Args: []string{}, Cwd: workspace, Access: wire.CommandAccess{ReadOnly: true},
		PersonID: "fixture-member", RunID: "run-1", TraceID: "trace-1",
		Language: "ja", TimeZone: "Asia/Tokyo",
	}, environment.Session{
		Resolved: wire.ResolvedGuestJson{Language: "ja"},
		Window:   environment.Window{URL: "http://host.microsandbox.internal:4567/host", Token: "stand-in", Port: 4567},
		Ports:    []uint16{4567},
	}
}

func TestAReadOnlyCommandRunsInItsOwnAreaWithOnlyWhatItIsGiven(t *testing.T) {
	t.Parallel()
	host, command, session := fixture(t)
	// The microVM sees each host path at its guest path.
	guest := func(path string) string {
		guest, err := environment.GuestPath(path)
		if err != nil {
			t.Fatal(err)
		}
		return guest
	}
	workspace, config := guest(command.Workspace), guest(filepath.Join(command.Workspace, ".guildbotics", "config"))
	var resolvedHost string
	reply, err := environment.Run(t.Context(), envtest.Guest(func(_ context.Context, entry environment.Entry) (wire.CommandReplyJson, error) {
		request, err := envtest.Request(entry)
		if err != nil {
			t.Fatal(err)
		}
		if request.Name != command.Name || request.Cwd != workspace || request.Invocation != nil ||
			request.Path != environment.CodeRoot+"/templates/commands/functions/get_os_ui_language.py" {
			t.Errorf("request %+v", request)
		}
		env := entry.Process.Env
		if env["HOME"] != environment.GuestHome || env["LANGUAGE"] != "ja" || env["TZ"] != "Asia/Tokyo" ||
			env["GUILDBOTICS_HOST_TOKEN"] != "stand-in" || env["GUILDBOTICS_HOST_URL"] != session.Window.URL ||
			env["GUILDBOTICS_CONFIG_DIR"] != config || env["GUILDBOTICS_WORKSPACE_ROOT"] != workspace ||
			env["GUILDBOTICS_IDENTITY_ROOT"] != guest(host.IdentityRoot) {
			t.Errorf("env %v", env)
		}
		if _, inherited := env["PATH"]; inherited {
			t.Error("the host's environment reached the guest")
		}
		if _, told := env["GOCACHE"]; told {
			t.Error("a read-only command is told of a build cache")
		}
		if !slices.Equal(entry.Process.Argv, environment.EntryArgv) || entry.Process.Cwd != workspace {
			t.Errorf("process %v in %s", entry.Process.Argv, entry.Process.Cwd)
		}
		facts, err := envtest.Facts(entry)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]vm.Mount{
			environment.CodeRoot:        {Guest: environment.CodeRoot, Host: host.Package, Readonly: true},
			workspace:                   {Guest: workspace},
			config:                      {Guest: config, Host: command.Config.Path(), Readonly: true},
			"/run/guildbotics/resolved": {Guest: "/run/guildbotics/resolved", Readonly: true},
		}
		identities := filepath.Join(host.IdentityRoot, ".guildbotics", "config", "team", "members")
		want[guest(identities)] = vm.Mount{Guest: guest(identities), Host: identities, Readonly: true}
		for i, mount := range entry.Boot.Mounts {
			if slices.ContainsFunc(entry.Boot.Mounts[i:], func(later vm.Mount) bool { return strings.HasPrefix(mount.Guest, later.Guest+"/") }) {
				t.Errorf("a later mount hides %s", mount.Guest)
			}
			if mount.Guest == "/run/guildbotics/resolved" {
				resolvedHost, mount.Host = mount.Host, ""
			}
			if want[mount.Guest] != mount || facts.Mounts[mount.Guest] != (mount.Guest == workspace) {
				t.Errorf("mount %+v, open %v", mount, facts.Mounts[mount.Guest])
			}
		}
		if len(entry.Boot.Mounts) != len(want) || facts.PersonID != "fixture-member" || len(facts.Inspected) != 0 {
			t.Errorf("mounts %+v, facts %+v", entry.Boot.Mounts, facts)
		}
		data, err := os.ReadFile(filepath.Join(resolvedHost, "resolved.json"))
		if want, _ := json.Marshal(session.Resolved); err != nil || string(data) != string(want) {
			t.Errorf("resolved %s %v", data, err)
		}
		if !entry.ReadOnly || entry.WorkspaceKey != environment.VolumeKey(command.Workspace) || entry.Boot.Snapshot != filepath.Join(host.Data, "msb", "snapshot") || !slices.Equal(entry.Boot.Network.HostPorts, []uint16{4567}) {
			t.Errorf("boot %+v", entry.Boot)
		}
		return wire.CommandReplyJson{TextOutput: "ja"}, nil
	}), host, command, session, nil)
	if err != nil || reply.TextOutput != "ja" {
		t.Errorf("%+v %v", reply, err)
	}
	if _, err := os.Stat(resolvedHost); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the resolved guest outlived the run: %v", err)
	}
}

// unavailable is a guest whose runtime cannot run on this device.
type unavailable struct{ t *testing.T }

func (u unavailable) Run(context.Context, environment.Entry) (wire.CommandReplyJson, error) {
	u.t.Error("the guest started on a device that refused it")
	return wire.CommandReplyJson{}, nil
}

func (unavailable) Machine() environment.Machine {
	return environment.Machine{Open: func(context.Context) (environment.ImageStore, error) {
		return nil, errNoRuntime
	}}
}

var errNoRuntime = errors.New("no runtime here")

func TestACommandTheDeviceRefusesDoesNotStart(t *testing.T) {
	t.Parallel()
	host, command, session := fixture(t)
	if _, err := environment.Run(t.Context(), unavailable{t}, host, command, session, nil); !errors.Is(err, errNoRuntime) {
		t.Errorf("%v", err)
	}
}

// A writable command's builds keep their results for the member's later
// commands, on a disk no other member's commands have.
func TestEachMembersWritableCommandsKeepABuildCacheOfTheirOwn(t *testing.T) {
	t.Parallel()
	host, command, session := fixture(t)
	command.Access.ReadOnly = false
	cache := func(person string) string {
		t.Helper()
		command.PersonID = person
		var folder string
		if _, err := environment.Run(t.Context(), envtest.Guest(func(_ context.Context, entry environment.Entry) (wire.CommandReplyJson, error) {
			env := entry.Process.Env
			i := slices.IndexFunc(entry.Boot.Mounts, func(m vm.Mount) bool { return m.Guest == env["GOCACHE"] })
			if i < 0 || !strings.HasPrefix(env["GOPATH"], env["GOCACHE"]+"/") {
				t.Fatalf("no build cache at %q, GOPATH %q: %+v", env["GOCACHE"], env["GOPATH"], entry.Boot.Mounts)
			}
			mount := entry.Boot.Mounts[i]
			if mount.Folder == "" || mount.Host != "" || mount.Readonly {
				t.Errorf("the build cache %+v", mount)
			}
			folder = mount.Folder
			// GuildBotics attaches it for the builds; work does not happen there.
			facts, err := envtest.Facts(entry)
			if open, told := facts.Mounts[mount.Guest]; err != nil || !told || open {
				t.Errorf("the build cache is told %v, open %v, %v", told, open, err)
			}
			return wire.CommandReplyJson{}, nil
		}), host, command, session, nil); err != nil {
			t.Fatal(err)
		}
		return folder
	}
	first := cache("fixture-member")
	if again, other := cache("fixture-member"), cache("other-member"); again != first || other == first {
		t.Errorf("the members build in %s, then %s, and %s", first, again, other)
	}
}
