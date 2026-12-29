package environment

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/vm"
)

// The runtime boundary records which namespace a process entered, and
// exposes the actual listeners the microVM can reach.
type areaRuntime struct {
	execution
	stops    []string
	commands [][]string
	failure  error
	busy     bool
}

func (m *areaRuntime) Capture(_ context.Context, argv []string, _ []byte, _ map[string]string, _ int) ([]byte, error) {
	m.commands = append(m.commands, argv)
	if argv[0] == "sh" {
		switch argv[4] {
		case "remove":
			if m.busy {
				return []byte("busy"), nil
			}
		case "usage":
			return []byte("2000\n1048576\n"), nil
		case "stop":
			m.stops = append(m.stops, argv[5])
			return nil, m.failure
		}
	}
	return nil, nil
}

func (m *areaRuntime) Exec(_ context.Context, p vm.Process, _ vm.Stop) (vm.Ended, error) {
	m.commands = append(m.commands, p.Argv)
	return vm.Ended{}, m.failure
}

func (m *areaRuntime) RunGuest(_ context.Context, p vm.GuestProcess, _ map[string]string, _ time.Time, _ <-chan struct{}) (vm.Output, error) {
	m.commands = append(m.commands, p.Argv)
	return vm.Output{}, nil
}

func TestClaudeSharesOneBootUntilTheLastWorkLeaves(t *testing.T) {
	machine := &claudeMachine{reply: "ready", dialogue: func(context.Context, attachRequest) error { return nil }}
	local := localClaude(t, machine, io.Discard)
	if _, err := local.Login(t.Context(), newPerson()); err != nil {
		t.Fatal(err)
	}
	runtime := &areaRuntime{}
	var boots []vm.Boot
	closed := 0
	start := func(_ string, b vm.Boot) (execution, func(), error) {
		boots = append(boots, b)
		return runtime, func() { closed++ }, nil
	}
	pool := &machinePool{admit: make(chan struct{}, 1), changed: make(chan struct{})}
	const window = "GUILDBOTICS_HOST_URL"
	run := func(name string, read bool) (*workArea, Entry) {
		t.Helper()
		host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, name) }))
		t.Cleanup(host.Close)
		port := uint16(host.Listener.Addr().(*net.TCPAddr).Port)
		cli := local.claude(Recipe{})
		cli.Slots, cli.LogicalCPUs, cli.ReadOnly = 2, 3, read
		e := Entry{Claude: &cli, Boot: vm.Boot{CPUs: 2, MemoryMiB: 1024, Network: vm.Network{Domains: []string{"example.org"}, HostPorts: []uint16{port}}, Mounts: []vm.Mount{{Guest: "/work", Host: t.TempDir()}}}, Process: vm.Process{Argv: EntryArgv, Cwd: "/work", Env: map[string]string{window: strings.Replace(host.URL, "127.0.0.1", "host.microsandbox.internal", 1) + "/host"}}}
		a, err := pool.enter(t.Context(), local.Home, &e, start)
		if err != nil {
			t.Fatal(err)
		}
		return a, e
	}
	check := func(e Entry, name string) {
		t.Helper()
		u := strings.Replace(e.Process.Env[window], "host.microsandbox.internal", "127.0.0.1", 1)
		response, err := http.Get(u)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		data, err := io.ReadAll(response.Body)
		if err != nil || string(data) != name {
			t.Fatalf("wrong window: %q %v", data, err)
		}
	}
	first, e := run("ticket", false)
	second, f := run("chat", true)
	if first.id == second.id || len(boots) != 1 || boots[0].CPUs != 3 || boots[0].MemoryMiB != 2048 || volumeAt(boots[0], "/login") != machine.volumes[0] {
		t.Fatal("boot did not reuse the existing login at the requested size")
	}
	if !strings.Contains(f.Boot.Setup[6], `"allowedDomains":[]`) || !strings.Contains(e.Boot.Setup[6], "example.org") {
		t.Fatal("policies are not per command")
	}
	check(e, "ticket")
	check(f, "chat")
	if _, err := first.Exec(t.Context(), e.Process, vm.Stop{}); err != nil {
		t.Fatal(err)
	}
	if _, err := first.RunGuest(t.Context(), vm.GuestProcess{Argv: []string{"git"}}, nil, time.Time{}, nil); err != nil {
		t.Fatal(err)
	}
	last := runtime.commands[len(runtime.commands)-2:]
	if last[0][5] != first.id || last[1][5] != first.id || !slices.Contains(last[1], claudeLoginDir) {
		t.Fatal("Git did not enter the same work with the login hidden")
	}
	if m, err := second.Metrics(t.Context()); err != nil || m.CPUMs() != 2 || *m.GuestMiB() != 1 {
		t.Fatalf("usage %+v %v", m, err)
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
	first.close()
	if closed != 0 || !slices.Equal(runtime.stops, []string{first.id}) {
		t.Fatal("stopping one work stopped another")
	}
	check(f, "chat")
	second.close()
	if err := <-deleted; err != nil || closed != 1 || len(machine.volumes) != 0 {
		t.Fatalf("delete: %v, closed %d", err, closed)
	}
	if _, err := os.Stat(boots[0].Mounts[0].Host); !os.IsNotExist(err) {
		t.Fatal("exchange directory survived shutdown")
	}
}

type areaVolumes struct{ home string }

func (v areaVolumes) Home() string                                       { return v.home }
func (areaVolumes) RemoveVolume(context.Context, string) error           { return nil }
func (areaVolumes) VolumeKeys(context.Context, string) ([]string, error) { return nil, nil }

func TestClaudeRetryDuringAnotherWork(t *testing.T) {
	local := localClaude(t, &claudeMachine{reply: "ready", dialogue: func(context.Context, attachRequest) error { return nil }}, io.Discard)
	if _, err := local.Login(t.Context(), newPerson()); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(local.Home, "claude-exchange", "boot-stale")
	if err := os.MkdirAll(stale, 0700); err != nil {
		t.Fatal(err)
	}
	pool := &machinePool{admit: make(chan struct{}, 1), changed: make(chan struct{})}
	machine := &areaRuntime{}
	boots := 0
	start := func(_ string, b vm.Boot) (execution, func(), error) {
		boots++
		if b.User != "root" {
			t.Error("area entry depends on the image user")
		}
		return machine, func() {}, nil
	}
	lease, err := PrepareRunFiles(t.TempDir(), strings.Repeat("a", 32))
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	enter := func(mounts ...vm.Mount) *workArea {
		t.Helper()
		c := local.claude(Recipe{})
		c.Slots = 2
		e := Entry{Claude: &c, Boot: vm.Boot{CPUs: 1, MemoryMiB: 512, Mounts: mounts}}
		a, err := pool.enter(t.Context(), local.Home, &e, start)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	other := enter()
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Error("stale exchange survived boot")
	}
	write := func(dir, name, value string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(lease.Path, "a", "old")
	write(lease.Path, "gone", "old")
	outside := t.TempDir()
	if runtime.GOOS != "windows" {
		if err := os.Symlink(outside, filepath.Join(lease.Path, "link")); err != nil {
			t.Fatal(err)
		}
	}
	volumes := []string{CheckoutFolder(VolumeKey("slot")), CacheFolder(VolumeKey("member"))}
	mounts := []vm.Mount{{Guest: "/work", Host: lease.Path}, {Guest: "/clone", Folder: volumes[0]}, {Guest: "/cache", Folder: volumes[1]}}
	previous := enter(mounts...)
	previous.close()
	for _, v := range volumes {
		if err := RemoveMemberFolder(t.Context(), areaVolumes{local.Home}, v); err != nil {
			t.Fatal(err)
		}
	}
	machine.busy = true
	c := local.claude(Recipe{})
	c.Slots = 2
	if _, err := pool.enter(t.Context(), local.Home, &Entry{Claude: &c, Boot: vm.Boot{CPUs: 1, MemoryMiB: 512, Mounts: mounts}}, start); err != ErrRunActive {
		t.Fatalf("reused busy retired folder: %v", err)
	}
	machine.busy = false
	machine.commands = nil
	retry := enter(mounts...)

	for i, v := range volumes {
		if len(machine.commands) <= i || machine.commands[i][4] != "remove" || machine.commands[i][5] != VolumeKey(v) {
			t.Errorf("missing removal before reuse: %s", v)
		}
	}

	dir := filepath.Join(pool.live.exchange, retry.id, "0")
	if err := os.Remove(filepath.Join(dir, "gone")); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		link := filepath.Join(dir, "link")
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(link, 0700); err != nil {
			t.Fatal(err)
		}
		write(link, "result", "safe")
		t.Chdir(dir)
		socket, err := net.ListenUnix("unix", &net.UnixAddr{Name: "socket", Net: "unix"})
		if err != nil {
			t.Fatal(err)
		}
		socket.SetUnlinkOnClose(false)
		socket.Close()
		t.Chdir(outside)
	}
	write(dir, "a", "updated")
	write(dir, "z", "new")
	if _, err := retry.Exec(t.Context(), vm.Process{}, vm.Stop{}); err != nil {
		t.Error(err)
	}
	for name, want := range map[string]string{"a": "updated", "z": "new"} {
		if got, err := os.ReadFile(filepath.Join(lease.Path, name)); err != nil || string(got) != want {
			t.Errorf("%s: %q %v", name, got, err)
		}
	}
	if _, err := os.Stat(filepath.Join(lease.Path, "gone")); !os.IsNotExist(err) {
		t.Error("deleted file survived")
	}
	if _, err := os.Stat(filepath.Join(outside, "result")); !os.IsNotExist(err) {
		t.Error("followed an old link")
	}
	if runtime.GOOS != "windows" {
		if got, err := os.ReadFile(filepath.Join(lease.Path, "link", "result")); err != nil || string(got) != "safe" {
			t.Error("missing replacement directory")
		}
		if _, err := os.Lstat(filepath.Join(lease.Path, "socket")); !os.IsNotExist(err) {
			t.Error("copied a socket")
		}
	}
	machine.commands = nil
	retry.close()
	machine.failure = io.ErrUnexpectedEOF
	if _, err := other.Exec(t.Context(), vm.Process{}, vm.Stop{}); err != machine.failure {
		t.Errorf("lost VM failure: %v", err)
	}
	other.close()
	for _, cmd := range machine.commands {
		if cmd[4] == "remove" {
			t.Error("removed fresh volume")
		}
	}
	if boots != 1 {
		t.Fatal("unnecessary reboot")
	}
	machine.failure = nil
	fresh := enter()
	fresh.close()
	if boots != 2 {
		t.Fatal("reused failed VM")
	}
}

type waitingPanel struct {
	execution
	ready  chan struct{}
	answer chan []byte
}

func (m waitingPanel) Capture(ctx context.Context, argv []string, _ []byte, env map[string]string, _ int) ([]byte, error) {
	if argv[4] != "probe" || !slices.Contains(argv, "guildbotics.guest.claude_usage") || env["CLAUDE_CONFIG_DIR"] != claudeRoot || env["GUILDBOTICS_HOST_URL"] != "" {
		return nil, os.ErrInvalid
	}
	close(m.ready)
	select {
	case data := <-m.answer:
		return data, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestClaudePanelDoesNotHoldUpWorkOrSurviveANewLogin(t *testing.T) {
	home := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		pool := &machinePool{}
		machinePools.Store(home, pool)
		defer machinePools.Delete(home)
		login := ClaudeLogin{Contract: "claude-ai", ID: "first", State: ClaudeReady}
		panel := waitingPanel{execution: &areaRuntime{}, ready: make(chan struct{}), answer: make(chan []byte)}
		area := &workArea{execution: panel, pool: pool, id: "work", loginID: login.ID}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		if err := os.WriteFile(claudeLoginFile(home), []byte(`{"state":"ready","contract":"claude-ai","id":"first","disk":"disk"}`), 0600); err != nil {
			t.Fatal(err)
		}
		pool.readings.add(area)
		local := LocalClaude{Home: home, Contract: login.Contract}
		reading := func() *base.ClaudeUsage { u, _ := ClaudeReading(home, login); return u }
		go local.ReadUsage(ctx)
		<-panel.ready
		if _, err := area.Exec(ctx, vm.Process{}, vm.Stop{}); err != nil || reading() != nil {
			t.Fatal("the unfinished probe affected the run")
		}
		panel.answer <- []byte(`{"checked_at":"2026-12-28T10:00:00Z","windows":[{"window":"session","used_percent":42,"resets_at":"2026-12-28T11:00:00Z"}]}`)
		synctest.Wait()
		cancel()
		if reading().Windows[0].UsedPercent != 42 {
			t.Fatal("lost idle reading")
		}
		login.ID = "next"
		if reading() != nil {
			t.Fatal("another login's reading")
		}
	})
}

func TestWorkspaceSharesBootWithSeparateNetworksAndLiveFiles(t *testing.T) {
	home := t.TempDir()
	pool := &machinePool{admit: make(chan struct{}, 1), changed: make(chan struct{})}
	runtime := &areaRuntime{}
	boots, closed := 0, 0
	start := func(login string, b vm.Boot) (execution, func(), error) {
		boots++
		if login != "" || b.MemoryMiB != 2048 || b.CPUs != 3 || slices.ContainsFunc(b.Mounts, func(m vm.Mount) bool { return m.Guest == "/login" }) {
			t.Fatal("unexpected login or VM size")
		}
		return runtime, func() { closed++ }, nil
	}
	run := func(read bool) *workArea {
		host := t.TempDir()
		jobs := NewGuestProcesses()
		e := Entry{AreaSize: AreaSize{Slots: 2, LogicalCPUs: 3}, WorkspaceKey: "example", ReadOnly: read, Processes: jobs,
			Boot: vm.Boot{MemoryMiB: 1024, CPUs: 2, Mounts: []vm.Mount{{Guest: "/sessions", Host: host}}, Network: vm.Network{HostPorts: []uint16{9443}, Domains: []string{"example.org"}}}}
		a, err := pool.enter(t.Context(), home, &e, start)
		if err != nil {
			t.Fatal(err)
		}
		network := runtime.commands[len(runtime.commands)-1]
		if network[4] != "network" || network[5] != a.id || network[6] != strconv.FormatBool(read) || !strings.HasPrefix(network[8], "9443:") {
			t.Fatal("wrong area or gateway")
		}
		if live := jobs.LivePath(host); live == host || !strings.Contains(live, a.id) {
			t.Fatal("capture missed live directory")
		}
		return a
	}
	first := run(false)
	second := run(true)
	if boots != 1 || first.id == second.id || runtime.commands[1][8] == runtime.commands[3][8] {
		t.Fatal("works did not get independent port leases in one boot")
	}
	first.close()
	if closed != 0 || !slices.Equal(runtime.stops, []string{first.id}) {
		t.Fatal("stopped sibling")
	}
	if _, err := second.RunGuest(t.Context(), vm.GuestProcess{Argv: []string{"git"}}, nil, time.Time{}, nil); err != nil {
		t.Fatal(err)
	}
	cmd := runtime.commands[len(runtime.commands)-1]
	if cmd[5] != second.id || cmd[len(cmd)-1] != "git" {
		t.Fatal("wrong guest process namespace")
	}
	second.close()
	if closed != 1 {
		t.Fatal("last work did not shut down VM")
	}
}

type startRuntime struct {
	GuestRuntime
	areaRuntime
	home    string
	bootErr error
	events  []string
}

func (r *startRuntime) Home() string { return r.home }
func (r *startRuntime) Boot(context.Context, vm.Boot) (RunningVM, error) {
	r.events = append(r.events, "boot")
	if r.bootErr != nil {
		return nil, r.bootErr
	}
	return r, nil
}
func (r *startRuntime) Close() {}
func (r *startRuntime) Exec(context.Context, vm.Process, vm.Stop) (vm.Ended, error) {
	r.events = append(r.events, "exec")
	return vm.Ended{Reply: []byte("{}\n")}, nil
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

func (r *startRuntime) VolumeKeys(context.Context, string) ([]string, error) { return nil, nil }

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
	runtime := &startRuntime{home: local.Home}
	cli := local.claude(Recipe{})
	_, err := (MicroVM{Runtime: runtime}).Run(ctx, Entry{Claude: &cli, Boot: vm.Boot{CPUs: 1, MemoryMiB: 1024}})
	if err != nil || ctx.Err() != nil || !slices.Equal(runtime.events, []string{"boot", "exec"}) {
		t.Fatalf("work waited for the probe: %v %v", err, runtime.events)
	}
	<-done
}

func TestMicroVMReportsStartOnlyAfterSuccessfulBoot(t *testing.T) {
	for _, bootErr := range []error{nil, errors.New("boot failed")} {
		r := &startRuntime{home: t.TempDir(), bootErr: bootErr}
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
