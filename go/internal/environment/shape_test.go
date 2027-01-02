package environment

import (
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/vm"
	"guildbotics/go/internal/wire"
)

// shapeMachine is a host whose paths are not as the host spells them: with
// a ".", and, as the OS hands them out on macOS, under /var, which the host
// spells /private/var.
type shapeMachine struct {
	host      Host
	workspace string
}

func newShapeMachine(t *testing.T) shapeMachine {
	t.Helper()
	root := filepath.Join(t.TempDir(), ".")
	pkg := filepath.Join(root, "checkout", "guildbotics")
	workspace := filepath.Join(root, "workspace")
	identities := filepath.Join(root, "identity")
	for _, dir := range []string{
		filepath.Join(root, "home"),
		filepath.Join(pkg, "templates", "commands", "functions"),
		filepath.Join(workspace, ".guildbotics", "config"),
		filepath.Join(workspace, ".guildbotics", "local", "run"),
		filepath.Join(identities, ".guildbotics", "config", "team", "members"),
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return shapeMachine{
		host:      Host{Data: filepath.Join(root, "data"), Home: filepath.Join(root, "home"), Package: pkg, IdentityRoot: identities},
		workspace: workspace,
	}
}

func (m shapeMachine) command(t *testing.T, path string, inspects ...wire.CommandAccessInspectsElem) Command {
	t.Helper()
	config, err := CopyConfiguration(m.host, m.workspace)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = config.Close() })
	return Command{
		Workspace: m.workspace, Config: config, PersonID: "mirabel", RunID: "trace-1", TraceID: "trace-1",
		WorkKind: "manual", WorkIdentity: "trace-1", Path: path, Name: "functions/get_os_ui_language",
		Access: wire.CommandAccess{Inspects: inspects, ReadOnly: true}, Args: []string{"a=1"},
		Cwd: filepath.Join(m.workspace, "somewhere"), Pipe: "input",
	}
}

func (m shapeMachine) packaged(name string) string {
	return filepath.Join(m.host.Package, "templates", "commands", "functions", name)
}

// hostNamed is path as the host spells it.
func hostNamed(t *testing.T, path string) string {
	t.Helper()
	normalized, err := base.NormalizePath(path, "")
	if err != nil {
		t.Fatal(err)
	}
	return normalized
}

// spelled is the host path as the microVM names it.
func spelled(t *testing.T, path string) string {
	t.Helper()
	guest, err := GuestPath(path)
	if err != nil {
		t.Fatal(err)
	}
	return guest
}

func mustShape(t *testing.T, host Host, c Command) *Shape {
	t.Helper()
	made, err := shape(host, c)
	if err != nil {
		t.Fatal(err)
	}
	return made
}

func commandFacts(t *testing.T, made *Shape) wire.CommandFactsJson {
	t.Helper()
	var facts wire.CommandFactsJson
	if err := json.Unmarshal([]byte(made.Env["GUILDBOTICS_COMMAND"]), &facts); err != nil {
		t.Fatal(err)
	}
	return facts
}

func must[T any](value T, err error) T {
	if err != nil {
		panic(err)
	}
	return value
}

func TestWhatIsNotThereIsNotMounted(t *testing.T) {
	t.Parallel()
	m := newShapeMachine(t)
	// Taking the copy of the configuration takes the workspace's write lock,
	// whose file is in local/run: gone after, nothing is there to inspect.
	run := m.command(t, m.packaged("x.py"), wire.CommandAccessInspectsElemDiagnostics)
	if err := os.RemoveAll(filepath.Join(m.workspace, ".guildbotics", "local", "run")); err != nil {
		t.Fatal(err)
	}
	made := mustShape(t, m.host, run)
	if facts := commandFacts(t, made); len(made.Mounts) != 4 || len(facts.Inspected) != 0 {
		t.Errorf("mounts %+v, inspected %v", made.Mounts, facts.Inspected)
	}
}

func TestWhatIsBoundOverTheWorkingDirectoryIsWhatIsThere(t *testing.T) {
	t.Parallel()
	m := newShapeMachine(t)
	config := hostNamed(t, filepath.Join(m.workspace, ".guildbotics", "config"))
	run := m.command(t, m.packaged("x.py"))
	run.Cwd = config
	made := mustShape(t, m.host, run)
	var atCwd []vm.Mount
	for _, mount := range made.Mounts {
		if mount.Guest == spelled(t, config) {
			atCwd = append(atCwd, mount)
		}
	}
	if !slices.Equal(atCwd, []vm.Mount{{Guest: spelled(t, config), Host: run.Config.Path(), Readonly: true}}) {
		t.Errorf("at the working directory %+v", atCwd)
	}
	if commandFacts(t, made).Mounts[spelled(t, config)] {
		t.Error("the configuration is open to work in")
	}
}

func TestOnlyTheCloneMountLetsTheGuestAddMoreThanTheRuntimeDefault(t *testing.T) {
	t.Parallel()
	m := newShapeMachine(t)
	clones := filepath.Join(m.workspace, ".guildbotics", "local", "clones", "mirabel")
	cwd := m.command(t, m.packaged("get_os_ui_language.py")).Cwd
	cloneGuest := spelled(t, hostNamed(t, clones))
	for _, readOnly := range []bool{true, false} {
		request := m.command(t, m.packaged("get_os_ui_language.py"), wire.CommandAccessInspectsElemConfig, wire.CommandAccessInspectsElemDiagnostics)
		request.Access.ReadOnly = readOnly
		request.Cwd = cwd
		made := mustShape(t, m.host, request)
		kinds := []string{
			CodeRoot, spelled(t, hostNamed(t, filepath.Join(m.workspace, ".guildbotics", "config"))),
			spelled(t, hostNamed(t, filepath.Join(m.workspace, ".guildbotics", "local", "run"))),
		}
		hasGuest := func(guest string) bool {
			return slices.ContainsFunc(made.Mounts, func(mount vm.Mount) bool { return mount.Guest == guest })
		}
		if readOnly {
			kinds = append(kinds, spelled(t, hostNamed(t, cwd)))
			if hasGuest(cloneGuest) {
				t.Error("a read-only command has the clones")
			}
		} else {
			kinds = append(kinds, cloneGuest, GoCacheDir)
		}
		for _, guest := range kinds {
			if !hasGuest(guest) {
				t.Errorf("%s is not mounted (%v)", guest, readOnly)
			}
		}
		for _, mount := range made.Mounts {
			if strings.HasPrefix(mount.Guest, GuestHome) {
				t.Errorf("%s is in the microVM's home", mount.Guest)
			}
			var expected uint32
			switch mount.Guest {
			case cloneGuest:
				expected = WorkDiskMiB
			case GoCacheDir:
				expected = BuildCacheQuotaMiB
			}
			if mount.QuotaMiB != expected {
				t.Errorf("%+v", mount)
			}
		}
	}
	if WorkDiskMiB != 256*1024 {
		t.Errorf("clones' disk %d MiB", WorkDiskMiB)
	}
}

func TestAPrivateRunCwdMountsOnlyItsOwnDirectory(t *testing.T) {
	t.Parallel()
	m := newShapeMachine(t)
	id := strings.Repeat("a", 32)
	otherLease, err := PrepareRunFiles(m.host.Data, strings.Repeat("b", 32))
	if err != nil {
		t.Fatal(err)
	}
	defer otherLease.Release()
	lease, err := PrepareRunFiles(m.host.Data, id)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	request := m.command(t, m.packaged("work.py"))
	request.RunID, request.Cwd, request.Access.ReadOnly = id, lease.Path, false
	made := mustShape(t, m.host, request)
	if !slices.ContainsFunc(made.Mounts, func(mount vm.Mount) bool { return mount.Host == hostNamed(t, lease.Path) && !mount.Readonly }) {
		t.Errorf("its directory is not mounted: %+v", made.Mounts)
	}
	if slices.ContainsFunc(made.Mounts, func(mount vm.Mount) bool {
		return mount.Host != "" && (otherLease.Path == mount.Host || strings.HasPrefix(otherLease.Path, mount.Host+string(filepath.Separator)))
	}) {
		t.Errorf("another run's directory is reached: %+v", made.Mounts)
	}
	if _, err := os.Stat(filepath.Join(m.host.Home, "Documents", "GuildBotics")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a grant was made: %v", err)
	}
	request.Access.ReadOnly = true
	read := mustShape(t, m.host, request)
	if slices.ContainsFunc(read.Mounts, func(mount vm.Mount) bool { return mount.Host == hostNamed(t, lease.Path) }) {
		t.Errorf("a read-only command reaches the run's files: %+v", read.Mounts)
	}
}
