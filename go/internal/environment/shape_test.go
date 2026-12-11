package environment

import (
	"encoding/json/v2"
	"errors"
	"maps"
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

func byGuest(mounts []vm.Mount) []vm.Mount {
	sorted := slices.Clone(mounts)
	slices.SortFunc(sorted, func(a, b vm.Mount) int { return strings.Compare(a.Guest, b.Guest) })
	return sorted
}

func TestHostDebugLevelsBecomeValidPythonLoggingNames(t *testing.T) {
	t.Parallel()
	m := newShapeMachine(t)
	run := m.command(t, m.packaged("get_os_ui_language.py"))
	debug := filepath.Join(m.workspace, ".guildbotics", "local", "debug.env")
	for input, expected := range map[string]string{
		"TRACE": "DEBUG", "WARN": "WARNING", "FATAL": "CRITICAL", "mystery": "INFO", `"DEBUG" # comment`: "DEBUG",
	} {
		if err := os.WriteFile(debug, []byte("LOG_LEVEL="+input+"\nAGNO_DEBUG=true\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		made := mustShape(t, m.host, run)
		if made.Env["LOG_LEVEL"] != expected || made.Env["AGNO_DEBUG"] != "true" {
			t.Errorf("%s: %s %s", input, made.Env["LOG_LEVEL"], made.Env["AGNO_DEBUG"])
		}
	}
}

func TestSelectedWorkflowCrossesTheVMBoundaryWithItsPayloadAndWorkIdentity(t *testing.T) {
	t.Parallel()
	m := newShapeMachine(t)
	c := m.command(t, m.packaged("get_os_ui_language.py"))
	invocation := `{"command":"workflows/ticket_driven_workflow","person_id":"mirabel","source":"routine",` +
		`"trigger_type":"ticket","run_id":"trace-1",` +
		`"payload":{"ticket_url":"local://tickets/90","max_completion_attempts":5},` +
		`"work":{"kind":"ticket","identity":"local://tickets/90"}}`
	c.Invocation = &wire.CommandRequestJsonInvocation{}
	if err := json.Unmarshal([]byte(invocation), c.Invocation); err != nil {
		t.Fatal(err)
	}
	c.WantsResult, c.Language = true, "ja"
	made := mustShape(t, m.host, c)
	// The invocation crosses as it was given.
	var want wire.CommandRequestJsonInvocation
	if err := json.Unmarshal([]byte(invocation), &want); err != nil {
		t.Fatal(err)
	}
	if sent, given := must(json.Marshal(made.Request.Invocation, json.Deterministic(true))),
		must(json.Marshal(want, json.Deterministic(true))); string(sent) != string(given) {
		t.Errorf("invocation %s, given %s", sent, given)
	}
	if string(made.Request.Invocation.Payload["ticket_url"]) != `"local://tickets/90"` || made.Request.Invocation.Work.Identity != "local://tickets/90" {
		t.Errorf("invocation %+v", made.Request.Invocation)
	}
	if !made.Request.WantsResult {
		t.Error("the result is not asked for")
	}
}

func must[T any](value T, err error) T {
	if err != nil {
		panic(err)
	}
	return value
}

func TestAReadOnlyCommandReadsAndWorksOnItsOwn(t *testing.T) {
	t.Parallel()
	m := newShapeMachine(t)
	run := m.command(t, m.packaged("get_os_ui_language.py"))
	run.Language = "ja_JP"
	made := mustShape(t, m.host, run)
	for i := 1; i < len(made.Mounts); i++ {
		if strings.Count(made.Mounts[i-1].Guest, "/") > strings.Count(made.Mounts[i].Guest, "/") {
			t.Errorf("%s is mounted after %s", made.Mounts[i].Guest, made.Mounts[i-1].Guest)
		}
	}
	cwd := spelled(t, hostNamed(t, filepath.Join(m.workspace, "somewhere")))
	config := hostNamed(t, filepath.Join(m.workspace, ".guildbotics", "config"))
	members := hostNamed(t, filepath.Join(m.host.IdentityRoot, ".guildbotics", "config", "team", "members"))
	want := byGuest([]vm.Mount{
		{Guest: cwd},
		{Guest: CodeRoot, Host: hostNamed(t, m.host.Package), Readonly: true},
		// The run's copy of the configuration, at the configuration's place.
		{Guest: spelled(t, config), Host: run.Config.Path(), Readonly: true},
		{Guest: spelled(t, members), Host: members, Readonly: true},
	})
	if got := byGuest(made.Mounts); !slices.Equal(got, want) {
		t.Errorf("mounts %+v, want %+v", got, want)
	}
	request := made.Request
	if made.Cwd != cwd || request.Cwd != cwd || request.Name != "functions/get_os_ui_language" ||
		request.Path != CodeRoot+"/templates/commands/functions/get_os_ui_language.py" ||
		!slices.Equal(request.Args, []string{"a=1"}) || request.Pipe != "input" || request.Invocation != nil || request.WantsResult {
		t.Errorf("request %+v", request)
	}
	facts := commandFacts(t, made)
	if !maps.Equal(facts.Mounts, wire.CommandFactsJsonMounts{cwd: true, CodeRoot: false, spelled(t, config): false, spelled(t, members): false}) ||
		len(facts.Inspected) != 0 || facts.RunID != "trace-1" || facts.TraceID != "trace-1" ||
		facts.WorkKind != "manual" || facts.WorkIdentity != "trace-1" || facts.PersonID != "mirabel" || !facts.Access.ReadOnly {
		t.Errorf("facts %+v", facts)
	}
	// The microVM's home is its own, never the host's.
	if made.Env["HOME"] != GuestHome || made.Env["LANGUAGE"] != "ja_JP" ||
		made.Env["GUILDBOTICS_WORKSPACE_ROOT"] != spelled(t, hostNamed(t, m.workspace)) ||
		made.Env["GUILDBOTICS_CONFIG_DIR"] != spelled(t, config) ||
		made.Env["GUILDBOTICS_IDENTITY_ROOT"] != spelled(t, hostNamed(t, m.host.IdentityRoot)) {
		t.Errorf("env %v", made.Env)
	}
}

func TestAnInspectingCommandIsToldWhereToLook(t *testing.T) {
	t.Parallel()
	m := newShapeMachine(t)
	path := filepath.Join(m.workspace, ".guildbotics", "config", "commands", "look.md")
	inspecting := m.command(t, path, wire.CommandAccessInspectsElemDiagnostics, wire.CommandAccessInspectsElemConfig)
	// The host resolved the command in the run's copy of the configuration.
	copied := inspecting.Config.Path()
	inspecting.Path = filepath.Join(copied, "commands", "look.md")
	made := mustShape(t, m.host, inspecting)
	run := hostNamed(t, filepath.Join(m.workspace, ".guildbotics", "local", "run"))
	config := hostNamed(t, filepath.Join(m.workspace, ".guildbotics", "config"))
	members := hostNamed(t, filepath.Join(m.host.IdentityRoot, ".guildbotics", "config", "team", "members"))
	// A command of the copy is where the configuration's own is.
	if made.Request.Path != spelled(t, hostNamed(t, path)) {
		t.Errorf("path %s", made.Request.Path)
	}
	want := byGuest([]vm.Mount{
		{Guest: spelled(t, hostNamed(t, filepath.Join(m.workspace, "somewhere")))},
		{Guest: CodeRoot, Host: hostNamed(t, m.host.Package), Readonly: true},
		{Guest: spelled(t, config), Host: copied, Readonly: true},
		{Guest: spelled(t, members), Host: members, Readonly: true},
		{Guest: spelled(t, run), Host: run, Readonly: true},
	})
	if got := byGuest(made.Mounts); !slices.Equal(got, want) {
		t.Errorf("mounts %+v, want %+v", got, want)
	}
	if facts := commandFacts(t, made); !maps.Equal(facts.Inspected, wire.CommandFactsJsonInspected{
		"config": spelled(t, config), "identities": spelled(t, members), "diagnostics": spelled(t, run),
		"templates": CodeRoot + "/templates",
	}) {
		t.Errorf("inspected %v", facts.Inspected)
	}
	// The host's UI language that is not known is not told.
	if _, told := made.Env["LANGUAGE"]; told {
		t.Error("LANGUAGE is told")
	}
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

func TestCopiedWorktreeIsAdmittedAsWorkableInCommandFacts(t *testing.T) {
	t.Parallel()
	m := newShapeMachine(t)
	request := m.command(t, m.packaged("get_os_ui_language.py"))
	request.Access.ReadOnly = false
	if err := os.MkdirAll(request.Cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	made := mustShape(t, m.host, request)
	if made.Copy == nil {
		t.Fatal("an ungranted working directory must use a copy")
	}
	if !commandFacts(t, made).Mounts[made.Copy.Guest] || made.Copy.Guest != made.Cwd {
		t.Errorf("copy %+v in %s", made.Copy, made.Cwd)
	}
	i := slices.IndexFunc(made.Mounts, func(mount vm.Mount) bool { return mount.Guest == made.Cwd })
	if mount := made.Mounts[i]; mount.Host != "" || mount.Readonly || mount.QuotaMiB != CloneQuotaMiB {
		t.Errorf("working directory %+v", mount)
	}
}

func TestACommandCannotWorkInWhatTheMicroVMKeepsForItself(t *testing.T) {
	t.Parallel()
	m := newShapeMachine(t)
	for _, readOnly := range []bool{true, false} {
		request := m.command(t, m.packaged("x.py"))
		request.Access.ReadOnly = readOnly
		request.Cwd = "/opt/guildbotics/home"
		_, err := shape(m.host, request)
		if failure, ok := errors.AsType[*vm.Failure](err); !ok || failure.Runtime ||
			!strings.Contains(failure.Text("en"), "/opt/guildbotics") {
			t.Errorf("a working directory over the microVM's home: %v", err)
		}
	}
}

func TestShapeKeepsGuestSpellingThroughPlanCopyAndPackagedCommandPaths(t *testing.T) {
	t.Parallel()
	m := newShapeMachine(t)
	for _, readOnly := range []bool{true, false} {
		request := m.command(t, m.packaged("x.py"))
		request.Access.ReadOnly = readOnly
		if err := os.MkdirAll(request.Cwd, 0o700); err != nil {
			t.Fatal(err)
		}
		made := mustShape(t, m.host, request)
		source := hostNamed(t, request.Cwd)
		guest := spelled(t, source)
		if made.Cwd != guest || made.Request.Cwd != guest || made.Env["HOME"] != GuestHome ||
			made.Request.Path != CodeRoot+"/templates/commands/functions/x.py" {
			t.Errorf("%v: %s %+v", readOnly, made.Cwd, made.Request)
		}
		if readOnly {
			if !slices.ContainsFunc(made.Mounts, func(mount vm.Mount) bool { return mount.Guest == guest && mount.Host == "" }) {
				t.Errorf("no scratch working directory in %+v", made.Mounts)
			}
		} else if made.Copy == nil || made.Copy.Host != source || made.Copy.Guest != guest {
			t.Errorf("copy %+v", made.Copy)
		}
		if strings.ContainsAny(made.Cwd, `\:`) {
			t.Errorf("working directory %s", made.Cwd)
		}
	}
}

func TestOnlyTheCloneMountLetsTheGuestAddMoreThanTheRuntimeDefault(t *testing.T) {
	t.Parallel()
	m := newShapeMachine(t)
	clones := filepath.Join(m.workspace, ".guildbotics", "local", "clones", "mirabel")
	for _, granted := range []string{"Documents/read", "Documents/write/work"} {
		if err := os.MkdirAll(filepath.Join(m.host.Home, granted), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cwd := filepath.Join(m.host.Home, "Documents", "write", "work")
	grants := filepath.Join(m.workspace, ".guildbotics", "config", "intelligences", GrantsFile)
	if err := os.MkdirAll(filepath.Dir(grants), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(grants, []byte("documents:\n  - path: Documents/read\n    access: read\n  - path: Documents/write\n    access: read_write\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cloneGuest := spelled(t, hostNamed(t, clones))
	home := func(relative string) string { return spelled(t, hostNamed(t, filepath.Join(m.host.Home, relative))) }
	sccache := spelled(t, hostNamed(t, SccacheDir(m.workspace, "mirabel")))
	for _, readOnly := range []bool{true, false} {
		request := m.command(t, m.packaged("get_os_ui_language.py"), wire.CommandAccessInspectsElemConfig, wire.CommandAccessInspectsElemDiagnostics)
		request.Access.ReadOnly = readOnly
		request.Cwd = cwd
		made := mustShape(t, m.host, request)
		// Every kind of mount is there: the code, what the command inspects,
		// the grants of either access, and a read-only command's empty
		// working directory or a writable command's clones and sccache disks.
		kinds := []string{
			CodeRoot, spelled(t, hostNamed(t, filepath.Join(m.workspace, ".guildbotics", "config"))),
			spelled(t, hostNamed(t, filepath.Join(m.workspace, ".guildbotics", "local", "run"))),
			home("Documents/read"), home("Documents/write"),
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
			kinds = append(kinds, cloneGuest, sccache)
		}
		for _, guest := range kinds {
			if !hasGuest(guest) {
				t.Errorf("%s is not mounted (%v)", guest, readOnly)
			}
		}
		// ~ reaches each grant under the host's home through a link of the
		// same name; the microVM's home is never a mount.
		if want := []Link{{"Documents/read", home("Documents/read")}, {"Documents/write", home("Documents/write")}}; !slices.Equal(made.Links, want) {
			t.Errorf("links %+v", made.Links)
		}
		for _, mount := range made.Mounts {
			if strings.HasPrefix(mount.Guest, GuestHome) {
				t.Errorf("%s is in the microVM's home", mount.Guest)
			}
			var expected uint32
			switch mount.Guest {
			case cloneGuest:
				expected = CloneVolumeMiB
			case sccache:
				expected = SccacheQuotaMiB
			}
			if mount.QuotaMiB != expected {
				t.Errorf("%+v", mount)
			}
		}
	}
	if CloneVolumeMiB != 256*1024 {
		t.Errorf("clones' disk %d MiB", CloneVolumeMiB)
	}
}

func TestOnlyAWritableCommandAttachesItsOwnMembersSccacheDisk(t *testing.T) {
	t.Parallel()
	m := newShapeMachine(t)
	cached := func(made *Shape) []vm.Mount {
		var mounts []vm.Mount
		for _, mount := range made.Mounts {
			if strings.HasPrefix(mount.Volume, SccacheVolumePrefix) {
				mounts = append(mounts, mount)
			}
		}
		return mounts
	}
	var volumes []string
	for _, person := range []string{"mirabel", "orrin"} {
		request := m.command(t, m.packaged("get_os_ui_language.py"))
		request.PersonID = person
		request.Access.ReadOnly = false
		if err := os.MkdirAll(request.Cwd, 0o700); err != nil {
			t.Fatal(err)
		}
		made := mustShape(t, m.host, request)
		own := hostNamed(t, SccacheDir(m.workspace, person))
		disks := cached(made)
		if len(disks) != 1 || disks[0].Guest != spelled(t, own) || disks[0].Host != "" || disks[0].Readonly ||
			disks[0].QuotaMiB != SccacheQuotaMiB {
			t.Fatalf("%s: %+v", person, disks)
		}
		volumes = append(volumes, disks[0].Volume)
		// The cache lives on the microVM's disk; the host has no directory.
		if _, err := os.Stat(own); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: %v", own, err)
		}
		if made.Env["SCCACHE_DIR"] != spelled(t, own) {
			t.Errorf("SCCACHE_DIR %s", made.Env["SCCACHE_DIR"])
		}
		// GuildBotics attaches it for the builds; work does not happen there.
		if open, told := commandFacts(t, made).Mounts[spelled(t, own)]; !told || open {
			t.Errorf("%s: told %v, open %v", person, told, open)
		}
		// A read-only command's sccache keeps its cache on the microVM's disk.
		request.Access.ReadOnly = true
		read := mustShape(t, m.host, request)
		if _, told := read.Env["SCCACHE_DIR"]; len(cached(read)) != 0 || told {
			t.Errorf("%s: a read-only command has the cache", person)
		}
	}
	// Each member's build results stay on a disk of its own.
	if volumes[0] == volumes[1] {
		t.Errorf("one disk %s", volumes[0])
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
	if made.Copy != nil {
		t.Errorf("copy %+v", made.Copy)
	}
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
