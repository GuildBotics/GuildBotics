package environment

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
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
}

func (m *areaRuntime) Capture(_ context.Context, argv []string, _ []byte, _ map[string]string, _ int) ([]byte, error) {
	m.commands = append(m.commands, argv)
	if argv[0] == "sh" {
		switch argv[4] {
		case "usage":
			return []byte("2000\n1048576\n"), nil
		case "stop":
			m.stops = append(m.stops, argv[5])
		}
	}
	return nil, nil
}

func (m *areaRuntime) Exec(_ context.Context, p vm.Process, _ vm.Stop) (vm.Ended, error) {
	m.commands = append(m.commands, p.Argv)
	return vm.Ended{}, nil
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
	pool := &claudePool{admit: make(chan struct{}, 1), changed: make(chan struct{})}
	const window = "GUILDBOTICS_HOST_URL"
	run := func(name string, read bool) (*claudeArea, Entry) {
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
