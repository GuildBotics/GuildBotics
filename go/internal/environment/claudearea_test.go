package environment

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/sampling"
	"guildbotics/go/internal/vm"
)

// areaVM stands in for the microVM runtime behind MicroVM. Each work's
// process is handed over on entered and runs until the test ends it; without
// entered it ends at once.
type areaVM struct {
	GuestRuntime
	RunningVM
	home    string
	bootErr error
	entered chan *areaWork
	// panel answers the usage probe of a running work.
	panel func(ctx context.Context, argv []string, env map[string]string) ([]byte, error)

	mu       sync.Mutex
	boots    []vm.Boot
	closed   int
	commands [][]string
	events   []string
	busy     bool
	stuck    bool
}

// areaWork is a work's process in the microVM.
type areaWork struct {
	process vm.Process
	end     chan error
	result  <-chan error
}

// areaCall is what a command line asks of the scripts inside the microVM, and
// of which work.
func areaCall(argv []string) (action, work string) {
	if len(argv) < 6 || argv[0] == "nsenter" {
		return "", ""
	}
	return argv[4], argv[5]
}

func (m *areaVM) Home() string                                         { return m.home }
func (m *areaVM) VolumeKeys(context.Context, string) ([]string, error) { return nil, nil }
func (m *areaVM) RemoveVolume(context.Context, string) error           { return nil }

func (m *areaVM) Boot(_ context.Context, b vm.Boot) (RunningVM, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.boots, m.events = append(m.boots, b), append(m.events, "boot")
	if m.bootErr != nil {
		return nil, m.bootErr
	}
	return m, nil
}

func (m *areaVM) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed++
}

func (m *areaVM) Capture(ctx context.Context, argv []string, _ []byte, env map[string]string, _ int) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.commands = append(m.commands, argv)
	switch action, _ := areaCall(argv); action {
	case "remove":
		if m.busy {
			return []byte("busy"), nil
		}
	case "usage":
		return []byte("2000\n1048576\n"), nil
	case "stop":
		if m.stuck {
			return nil, io.ErrUnexpectedEOF
		}
	case "probe":
		m.mu.Unlock()
		defer m.mu.Lock()
		return m.panel(ctx, argv, env)
	}
	return nil, nil
}

func (m *areaVM) Exec(_ context.Context, p vm.Process, _ vm.Stop) (vm.Ended, error) {
	m.mu.Lock()
	m.events = append(m.events, "exec")
	m.mu.Unlock()
	var err error
	if m.entered != nil {
		work := &areaWork{process: p, end: make(chan error)}
		m.entered <- work
		err = <-work.end
	}
	return vm.Ended{Reply: []byte("{}\n")}, err
}

func (m *areaVM) RunGuest(_ context.Context, p vm.GuestProcess, _ map[string]string, _ time.Time, _ <-chan struct{}) (vm.Output, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.commands = append(m.commands, p.Argv)
	return vm.Output{}, nil
}

// start runs e and waits until its process is in the microVM.
func (m *areaVM) start(t *testing.T, e Entry) *areaWork {
	t.Helper()
	return m.launch(t, func() error {
		_, err := MicroVM{Runtime: m}.Run(t.Context(), e)
		return err
	})
}

// launch is the work run starts, once its process is in the microVM.
func (m *areaVM) launch(t *testing.T, run func() error) *areaWork {
	t.Helper()
	result := make(chan error, 1)
	go func() { result <- run() }()
	select {
	case work := <-m.entered:
		work.result = result
		return work
	case err := <-result:
		t.Fatalf("the work did not start: %v", err)
		return nil
	}
}

// refused is why e did not start.
func (m *areaVM) refused(t *testing.T, ctx context.Context, e Entry) error {
	t.Helper()
	result := make(chan error, 1)
	go func() {
		_, err := MicroVM{Runtime: m}.Run(ctx, e)
		result <- err
	}()
	select {
	case <-m.entered:
		t.Fatal("the work joined the microVM")
		return nil
	case err := <-result:
		return err
	}
}

// stop ends the work's process with err, and waits for what its run answers.
func (w *areaWork) stop(t *testing.T, err error) {
	t.Helper()
	w.end <- err
	if got := <-w.result; !errors.Is(got, err) {
		t.Fatalf("the run answered %v, want %v", got, err)
	}
}

func (w *areaWork) id() string {
	_, id := areaCall(w.process.Argv)
	return id
}

// asked are the works the microVM was asked action for, in order, since the
// command numbered from.
func (m *areaVM) asked(action string, from int) []string {
	var works []string
	for _, argv := range m.ran()[from:] {
		if called, work := areaCall(argv); called == action {
			works = append(works, work)
		}
	}
	return works
}

// ran are the commands the microVM ran, in order.
func (m *areaVM) ran() [][]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.commands)
}

// git is the command line of the one Git process the host had run.
func (m *areaVM) git(t *testing.T) []string {
	t.Helper()
	commands := slices.DeleteFunc(m.ran(), func(argv []string) bool { return argv[len(argv)-1] != "git" })
	if len(commands) != 1 {
		t.Fatalf("Git ran as %q", commands)
	}
	return commands[0]
}

// signedIn is a machine whose person is signed in to Claude Code, and the
// stand-in its works run on.
func signedIn(t *testing.T) (LocalClaude, *claudeMachine, *areaVM) {
	t.Helper()
	machine := &claudeMachine{reply: "ready", dialogue: func(context.Context, attachRequest) error { return nil }}
	local := localClaude(t, machine, io.Discard)
	if _, err := local.Login(t.Context(), newPerson()); err != nil {
		t.Fatal(err)
	}
	return local, machine, &areaVM{home: local.Home, entered: make(chan *areaWork)}
}

// claudeEntry is a work of the person signed in on a machine with two slots.
func claudeEntry(local LocalClaude, mounts ...vm.Mount) Entry {
	cli := local.claude(Recipe{})
	cli.Slots = 2
	return Entry{Claude: &cli, Boot: vm.Boot{CPUs: 1, MemoryMiB: 512, Mounts: mounts}}
}

func TestClaudeSharesOneBootUntilTheLastWorkLeaves(t *testing.T) {
	local, machine, runtime := signedIn(t)
	login := machine.volumes[0]
	stale := filepath.Join(local.Home, "claude-exchange", "boot-stale")
	mkdir(t, stale)
	const window = "GUILDBOTICS_HOST_URL"
	var usage sampling.Usage
	git := NewGuestProcesses()
	run := func(name string, read bool) *areaWork {
		t.Helper()
		host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, name) }))
		t.Cleanup(host.Close)
		e := claudeEntry(local, vm.Mount{Guest: "/work", Host: t.TempDir()})
		e.Claude.LogicalCPUs, e.Claude.ReadOnly = 3, read
		e.Boot.CPUs, e.Boot.MemoryMiB = 2, 1024
		e.Boot.Network = vm.Network{Domains: []string{"example.org"}, HostPorts: []uint16{uint16(host.Listener.Addr().(*net.TCPAddr).Port)}}
		e.Process = vm.Process{Argv: EntryArgv, Cwd: "/work", Env: map[string]string{window: strings.Replace(host.URL, "127.0.0.1", "host.microsandbox.internal", 1) + "/host"}}
		if read {
			e.Usage = &usage
		} else {
			e.Processes = git
		}
		return runtime.start(t, e)
	}
	check := func(w *areaWork, name string) {
		t.Helper()
		response, err := http.Get(strings.Replace(w.process.Env[window], "host.microsandbox.internal", "127.0.0.1", 1))
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if data, err := io.ReadAll(response.Body); err != nil || string(data) != name {
			t.Fatalf("wrong window: %q %v", data, err)
		}
	}
	first, second := run("ticket", false), run("chat", true)
	boot := runtime.boots[0]
	if first.id() == second.id() || len(runtime.boots) != 1 || boot.User != "root" || boot.CPUs != 3 || boot.MemoryMiB != 2048 || volumeAt(boot, "/login") != login {
		t.Fatalf("the works do not share one boot of the login at the requested size: %+v", runtime.boots)
	}
	if exists(stale) {
		t.Error("the files of a crashed boot survived the next one")
	}
	// Each work's tools have the network of their own command.
	var reach []bool
	for _, argv := range runtime.ran() {
		if policy := strings.Join(argv, " "); strings.Contains(policy, `"allowedDomains"`) {
			reach = append(reach, strings.Contains(policy, `"allowedDomains":["example.org"]`))
		}
	}
	if !slices.Equal(reach, []bool{true, false}) {
		t.Errorf("the works' tools reach their domains: %v", reach)
	}
	check(first, "ticket")
	check(second, "chat")
	if _, err := git.Execute(t.Context(), vm.GuestProcess{Argv: []string{"git"}}); err != nil {
		t.Fatal(err)
	}
	if argv := runtime.git(t); !slices.Contains(argv, first.id()) || !slices.Contains(argv, claudeLoginDir) {
		t.Errorf("Git did not enter the same work with the login hidden: %q", argv)
	}
	deleted := make(chan error, 1)
	go func() { deleted <- local.Delete(t.Context()) }()
	for {
		gate, err := base.TryLock(filepath.Join(local.Home, "claude-login.lock"))
		if err != nil {
			t.Fatal(err)
		}
		if gate == nil {
			break
		}
		gate.Release()
		select {
		case err := <-deleted:
			t.Fatalf("early delete: %v", err)
		case <-time.After(time.Millisecond):
		}
	}
	first.stop(t, nil)
	if stopped := runtime.asked("stop", 0); runtime.closed != 0 || !slices.Equal(stopped, []string{first.id()}) {
		t.Fatalf("stopping one work stopped another: %v, closed %d", stopped, runtime.closed)
	}
	check(second, "chat")
	select {
	case err := <-deleted:
		t.Fatalf("the login went under a work: %v", err)
	default:
	}
	second.stop(t, nil)
	if err := <-deleted; err != nil || runtime.closed != 1 || len(machine.volumes) != 0 {
		t.Fatalf("delete: %v, closed %d, left %v", err, runtime.closed, machine.volumes)
	}
	if usage.CPUMs == nil || *usage.CPUMs != 2 || usage.GuestPeakMemoryMiB == nil || *usage.GuestPeakMemoryMiB != 1 {
		t.Errorf("usage %+v", usage)
	}
	if exists(boot.Mounts[0].Host) {
		t.Error("the files of the boot survived its shutdown")
	}
}

// readyGuest is a MicroVM on a device that refuses nothing.
type readyGuest struct{ MicroVM }

func (readyGuest) Machine() Machine { return deviceMachine(nil) }

// Claude Code's tools build with the member's cache, and write only there, in
// the work's directory, in the member's clones and in /tmp.
func TestClaudeCodesToolsWriteOnlyWhereTheCommandWorksAndBuilds(t *testing.T) {
	local, _, runtime := signedIn(t)
	host, workspace := deviceFixture(t)
	config, err := CopyConfiguration(host, workspace)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = config.Close() })
	cli := local.claude(Recipe{})
	command := Command{
		Workspace: workspace, Config: config, PersonID: "mirabel", RunID: "trace-1", Claude: &cli, Tools: []string{ClaudeTool}, Elsewhere: true,
		Path: filepath.Join(host.Package, "templates", "commands", "functions", "get_os_ui_language.py"), Cwd: filepath.Join(workspace, "somewhere"),
	}
	work := runtime.launch(t, func() error {
		_, err := Run(t.Context(), readyGuest{MicroVM{Runtime: runtime}}, host, command, Session{}, nil)
		return err
	})
	var cache string
	var write []string
	for _, argv := range runtime.ran() {
		if action, _ := areaCall(argv); action == "make" {
			// Its disks are named by kind, key and place.
			cache = argv[slices.Index(argv, "cache")+2]
		}
		if i := slices.Index(argv, claudePolicy); i >= 0 {
			var settings struct {
				Sandbox struct {
					Filesystem struct {
						Write []string `json:"allowWrite"`
					} `json:"filesystem"`
				} `json:"sandbox"`
			}
			if err := json.Unmarshal([]byte(argv[i+1]), &settings); err != nil {
				t.Fatal(err)
			}
			write = settings.Sandbox.Filesystem.Write
		}
	}
	if env := work.process.Env; env["GOCACHE"] != cache || env["GOPATH"] != cache+"/gopath" {
		t.Errorf("the cache at %q, GOCACHE %q, GOPATH %q", cache, env["GOCACHE"], env["GOPATH"])
	}
	want := []string{
		"/tmp", cache, spelled(t, hostNamed(t, command.Cwd)),
		spelled(t, hostNamed(t, filepath.Join(workspace, ".guildbotics", "local", "clones", "mirabel"))),
	}
	slices.Sort(write)
	slices.Sort(want)
	if !slices.Equal(write, want) {
		t.Errorf("the tools write %q, want %q", write, want)
	}
	work.stop(t, nil)
}

// A checkout or cache given up is deleted in the microVM before a later work
// gets the one of the same name, and not while another work uses it.
func TestAWorkGetsNoRetiredFolderOfAnEarlierOne(t *testing.T) {
	local, _, runtime := signedIn(t)
	other := runtime.start(t, claudeEntry(local))
	folders := []string{CheckoutFolder(VolumeKey("slot")), CacheFolder(VolumeKey("member"))}
	entry := func() Entry {
		return claudeEntry(local, vm.Mount{Guest: "/clone", Folder: folders[0]}, vm.Mount{Guest: "/cache", Folder: folders[1]})
	}
	runtime.start(t, entry()).stop(t, nil)
	if removed := runtime.asked("remove", 0); len(removed) != 0 {
		t.Errorf("removed folders in use: %v", removed)
	}
	for _, folder := range folders {
		if err := RemoveMemberFolder(t.Context(), runtime, folder); err != nil {
			t.Fatal(err)
		}
	}
	runtime.busy = true
	if err := runtime.refused(t, t.Context(), entry()); !errors.Is(err, ErrRunActive) {
		t.Fatalf("reused a retired folder another work still has: %v", err)
	}
	runtime.busy = false
	before := len(runtime.ran())
	retry := runtime.start(t, entry())
	var order []string
	for _, argv := range runtime.ran()[before:] {
		action, name := areaCall(argv)
		switch action {
		case "remove":
			order = append(order, name)
		case "make":
			order = append(order, action)
		}
	}
	if want := []string{VolumeKey(folders[0]), VolumeKey(folders[1]), "make"}; !slices.Equal(order, want) {
		t.Errorf("before the work %q, want %q", order, want)
	}
	before = len(runtime.ran())
	retry.stop(t, nil)
	other.stop(t, nil)
	if removed := runtime.asked("remove", before); len(removed) != 0 || len(runtime.boots) != 1 {
		t.Errorf("removed the folders made anew: %v, %d boots", removed, len(runtime.boots))
	}
}

// What a work leaves in its writable directory replaces the host's, and
// neither an old nor a new entry of it leads the host elsewhere.
func TestAWorksFilesReplaceTheHostsThroughNoLink(t *testing.T) {
	local, _, vms := signedIn(t)
	lease, err := PrepareRunFiles(t.TempDir(), strings.Repeat("a", 32))
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	write(t, filepath.Join(lease.Path, "a"), "old")
	write(t, filepath.Join(lease.Path, "gone"), "old")
	outside := t.TempDir()
	links := runtime.GOOS != "windows"
	if links {
		if err := os.Symlink(outside, filepath.Join(lease.Path, "link")); err != nil {
			t.Fatal(err)
		}
	}
	var live string
	e := claudeEntry(local, vm.Mount{Guest: "/work", Host: lease.Path})
	e.LiveMount = func(_, path string) { live = path }
	work := vms.start(t, e)
	if err := os.Remove(filepath.Join(live, "gone")); err != nil {
		t.Fatal(err)
	}
	if links {
		link := filepath.Join(live, "link")
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
		mkdir(t, link)
		write(t, filepath.Join(link, "result"), "safe")
		t.Chdir(live)
		socket, err := net.ListenUnix("unix", &net.UnixAddr{Name: "socket", Net: "unix"})
		if err != nil {
			t.Fatal(err)
		}
		socket.SetUnlinkOnClose(false)
		socket.Close()
		t.Chdir(outside)
	}
	write(t, filepath.Join(live, "a"), "updated")
	write(t, filepath.Join(live, "z"), "new")
	work.stop(t, nil)
	for name, want := range map[string]string{"a": "updated", "z": "new"} {
		if got, err := os.ReadFile(filepath.Join(lease.Path, name)); err != nil || string(got) != want {
			t.Errorf("%s: %q %v", name, got, err)
		}
	}
	if exists(filepath.Join(lease.Path, "gone")) {
		t.Error("deleted file survived")
	}
	if links {
		if exists(filepath.Join(outside, "result")) {
			t.Error("followed an old link")
		}
		if got, err := os.ReadFile(filepath.Join(lease.Path, "link", "result")); err != nil || string(got) != "safe" {
			t.Errorf("missing replacement directory: %q %v", got, err)
		}
		if _, err := os.Lstat(filepath.Join(lease.Path, "socket")); !os.IsNotExist(err) {
			t.Error("copied a socket")
		}
	}
}

// A work that could not be stopped may still run in the microVM: no later
// work joins it there.
func TestNoWorkJoinsAMicroVMThatCouldNotStopOne(t *testing.T) {
	local, _, runtime := signedIn(t)
	other := runtime.start(t, claudeEntry(local))
	failed := runtime.start(t, claudeEntry(local))
	runtime.stuck = true
	failed.stop(t, io.ErrUnexpectedEOF)
	runtime.stuck = false
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if err := runtime.refused(t, ctx, claudeEntry(local)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	other.stop(t, nil)
	runtime.start(t, claudeEntry(local)).stop(t, nil)
	if len(runtime.boots) != 2 || runtime.closed != 2 {
		t.Errorf("%d boots, %d closed", len(runtime.boots), runtime.closed)
	}
}

func TestClaudePanelDoesNotHoldUpWorkOrSurviveANewLogin(t *testing.T) {
	local, _, runtime := signedIn(t)
	reading := func() *base.ClaudeUsage {
		t.Helper()
		login, err := ReadClaudeLogin(local.Home, local.Contract)
		if err != nil {
			t.Fatal(err)
		}
		usage, _ := ClaudeReading(local.Home, login)
		return usage
	}
	asked := make(chan struct{})
	runtime.panel = func(ctx context.Context, argv []string, env map[string]string) ([]byte, error) {
		if !slices.Contains(argv, "guildbotics.guest.claude_usage") || env["CLAUDE_CONFIG_DIR"] != claudeRoot || env["GUILDBOTICS_HOST_URL"] != "" {
			t.Errorf("probe %q with %v", argv, env)
		}
		close(asked)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	work := runtime.start(t, claudeEntry(local))
	read := make(chan struct{})
	go func() { defer close(read); local.ReadUsage(t.Context()) }()
	<-asked
	work.stop(t, nil)
	<-read
	if usage := reading(); usage != nil {
		t.Fatalf("an unfinished probe left %+v", usage)
	}
	runtime.panel = func(context.Context, []string, map[string]string) ([]byte, error) {
		return []byte(`{"checked_at":"2026-12-28T10:00:00Z","windows":[{"window":"session","used_percent":42,"resets_at":"2026-12-28T11:00:00Z"}]}`), nil
	}
	work = runtime.start(t, claudeEntry(local))
	local.ReadUsage(t.Context())
	work.stop(t, nil)
	if usage := reading(); usage == nil || usage.Windows[0].UsedPercent != 42 {
		t.Fatalf("the reading went with the work: %+v", usage)
	}
	if _, err := local.Login(t.Context(), newPerson()); err != nil {
		t.Fatal(err)
	}
	if usage := reading(); usage != nil {
		t.Fatalf("another login's reading: %+v", usage)
	}
}

func TestWorkspaceSharesBootWithSeparateNetworksAndLiveFiles(t *testing.T) {
	runtime := &areaVM{home: t.TempDir(), entered: make(chan *areaWork)}
	type forwarded struct{ work, readOnly, port string }
	var networks []forwarded
	run := func(read bool) (*areaWork, *GuestProcesses) {
		t.Helper()
		host, jobs := t.TempDir(), NewGuestProcesses()
		work := runtime.start(t, Entry{AreaSize: AreaSize{Slots: 2, LogicalCPUs: 3}, WorkspaceKey: "example", ReadOnly: read, Processes: jobs,
			Boot: vm.Boot{MemoryMiB: 1024, CPUs: 2, Mounts: []vm.Mount{{Guest: "/sessions", Host: host}}, Network: vm.Network{HostPorts: []uint16{9443}, Domains: []string{"example.org"}}}})
		// A session is captured from the directory the work writes to.
		if live := jobs.LivePath(host); live == host || !exists(live) {
			t.Errorf("no live directory of %s: %s", host, live)
		}
		commands := runtime.ran()
		network := commands[len(commands)-1]
		if action, id := areaCall(network); action != "network" || id != work.id() {
			t.Fatalf("the work has no network of its own: %q", network)
		}
		port, found := strings.CutPrefix(network[len(network)-1], "9443:")
		if !found {
			t.Errorf("the window is not forwarded: %q", network)
		}
		networks = append(networks, forwarded{work.id(), network[6], port})
		return work, jobs
	}
	first, _ := run(false)
	second, git := run(true)
	boot := runtime.boots[0]
	if len(runtime.boots) != 1 || boot.MemoryMiB != 2048 || boot.CPUs != 3 || slices.ContainsFunc(boot.Mounts, func(m vm.Mount) bool { return m.Guest == "/login" }) {
		t.Fatalf("the works do not share one boot without a login at the requested size: %+v", runtime.boots)
	}
	if networks[0].work == networks[1].work || networks[0].port == networks[1].port || networks[0].readOnly != "false" || networks[1].readOnly != "true" {
		t.Fatalf("the works' networks: %+v", networks)
	}
	first.stop(t, nil)
	if stopped := runtime.asked("stop", 0); runtime.closed != 0 || !slices.Equal(stopped, []string{first.id()}) {
		t.Fatalf("stopped the other work: %v, closed %d", stopped, runtime.closed)
	}
	if _, err := git.Execute(t.Context(), vm.GuestProcess{Argv: []string{"git"}}); err != nil {
		t.Fatal(err)
	}
	if argv := runtime.git(t); !slices.Contains(argv, second.id()) {
		t.Errorf("Git ran in another work: %q", argv)
	}
	second.stop(t, nil)
	if runtime.closed != 1 {
		t.Error("the last work did not shut the microVM down")
	}
}

func TestClaudeUsageWaitsForDemandAfterFailureAndExpiry(t *testing.T) {
	machine := &claudeMachine{reply: "ready", dialogue: func(context.Context, attachRequest) error { return nil }}
	local := localClaude(t, machine, io.Discard)
	if _, err := local.Login(t.Context(), newPerson()); err != nil {
		t.Fatal(err)
	}
	login, err := ReadClaudeLogin(local.Home, local.Contract)
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		defer machinePools.Delete(local.Home)
		initial := len(machine.boots)
		request := func(want int, percent float64) {
			t.Helper()
			local.ReadUsage(t.Context())
			usage, _ := ClaudeReading(local.Home, login)
			if len(machine.boots)-initial != want || usage == nil || usage.Windows[0].UsedPercent != percent {
				t.Fatalf("boots %d, usage %+v", len(machine.boots)-initial, usage)
			}
		}
		reply := func(percent string) string {
			return `{"checked_at":"` + time.Now().Format(time.RFC3339) + `","windows":[{"window":"week","used_percent":` + percent + `}]}`
		}
		machine.reply = reply("23")
		request(1, 23)
		time.Sleep(5*time.Minute - time.Second)
		request(1, 23)
		time.Sleep(time.Minute)
		if len(machine.boots) != initial+1 {
			t.Fatal("boot without a request")
		}
		machine.reply = "null"
		request(2, 23)
		time.Sleep(29 * time.Second)
		request(2, 23)
		time.Sleep(time.Second)
		machine.reply = reply("42")
		request(3, 42)
	})
}

type idlePanel struct {
	*claudeMachine
	ready chan struct{}
}

func (m idlePanel) Once(ctx context.Context, _ vm.Boot, p vm.Process) (vm.Ended, error) {
	if !slices.Contains(p.Argv, "guildbotics.guest.claude_usage") {
		return vm.Ended{}, os.ErrInvalid
	}
	close(m.ready)
	<-ctx.Done()
	return vm.Ended{}, ctx.Err()
}

func TestWorkInterruptsIdleClaudePanel(t *testing.T) {
	machine := &claudeMachine{reply: "ready", dialogue: func(context.Context, attachRequest) error { return nil }}
	local := localClaude(t, machine, io.Discard)
	if _, err := local.Login(t.Context(), newPerson()); err != nil {
		t.Fatal(err)
	}
	panel := idlePanel{machine, make(chan struct{})}
	local.Runtime = panel
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); local.ReadUsage(ctx) }()
	select {
	case <-panel.ready:
	case <-done:
		t.Fatal("no idle probe")
	}
	runtime := &areaVM{home: local.Home}
	cli := local.claude(Recipe{})
	_, err := (MicroVM{Runtime: runtime}).Run(ctx, Entry{Claude: &cli, Boot: vm.Boot{CPUs: 1, MemoryMiB: 1024}})
	if err != nil || ctx.Err() != nil || !slices.Equal(runtime.events, []string{"boot", "exec"}) {
		t.Fatalf("work waited for the probe: %v %v", err, runtime.events)
	}
	<-done
}

func TestMicroVMReportsStartOnlyAfterSuccessfulBoot(t *testing.T) {
	for _, bootErr := range []error{nil, errors.New("boot failed")} {
		r := &areaVM{home: t.TempDir(), bootErr: bootErr}
		guest := MicroVM{Runtime: r}
		_, err := guest.Run(t.Context(), Entry{
			WorkspaceKey: "workspace",
			Boot:         vm.Boot{CPUs: 1, MemoryMiB: 1024},
			Started:      func() { r.events = append(r.events, "started") },
		})
		want := []string{"boot", "started", "exec"}
		if bootErr != nil {
			want = []string{"boot"}
		}
		if !errors.Is(err, bootErr) || !slices.Equal(r.events, want) {
			t.Errorf("boot error %v: events %v, error %v", bootErr, r.events, err)
		}
	}
}
