package environment

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json/v2"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/vm"
)

// A login shows a link and takes a code: neither is real.
const (
	loginLink = "https://claude.example/oauth?code=fictitious-link"
	loginCode = "fictitious-code"
)

// person is the terminal of whoever signs in: they type the code once they see
// the link, and widen the window meanwhile.
type person struct {
	typed   chan []byte
	mu      sync.Mutex
	shown   bytes.Buffer
	columns int
	raw     int
}

func newPerson() *person { return &person{typed: make(chan []byte, 1), columns: 80} }

func (p *person) Read(data []byte) (int, error) {
	typed, open := <-p.typed
	if !open {
		return 0, io.EOF
	}
	return copy(data, typed), nil
}

func (p *person) Write(data []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.shown.Write(data)
}

func (p *person) Raw() (func(), error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.raw++
	return func() { p.mu.Lock(); p.raw--; p.mu.Unlock() }, nil
}

func (p *person) Size() (int, int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.columns, 24
}

// claudeMachine stands in for the microVM runtime of a machine. dialogue is
// what the process in the microVM does with its connection to the terminal,
// and reply the word it prints last.
type claudeMachine struct {
	volumes  []string
	boots    []vm.Boot
	runs     []vm.Process
	builds   int
	reply    string
	dialogue func(ctx context.Context, request attachRequest) error
}

func (m *claudeMachine) VolumeKeys(_ context.Context, prefix string) ([]string, error) {
	var keys []string
	for _, name := range m.volumes {
		if key, found := strings.CutPrefix(name, prefix); found {
			keys = append(keys, key)
		}
	}
	return keys, nil
}

func (m *claudeMachine) RemoveDisk(_ context.Context, name string) error {
	m.volumes = slices.DeleteFunc(m.volumes, func(held string) bool { return held == name })
	return nil
}

func (m *claudeMachine) BuildSnapshot(_ context.Context, b vm.Build) (string, error) {
	m.builds++
	path := filepath.Join(b.Dir, b.Name(""))
	return path, os.MkdirAll(path, 0o700)
}

func (m *claudeMachine) RemoveSnapshot(_ context.Context, path string) error {
	return os.RemoveAll(path)
}

func (m *claudeMachine) Once(ctx context.Context, b vm.Boot, p vm.Process) (vm.Ended, error) {
	m.boots, m.runs = append(m.boots, b), append(m.runs, p)
	for _, mount := range b.Mounts {
		if mount.Volume != "" && !slices.Contains(m.volumes, mount.Volume) {
			m.volumes = append(m.volumes, mount.Volume)
		}
	}
	if len(p.Stdin) != 0 {
		var request attachRequest
		if err := json.Unmarshal(p.Stdin, &request); err != nil {
			return vm.Ended{}, err
		}
		if err := m.dialogue(ctx, request); err != nil {
			return vm.Ended{}, err
		}
	}
	return vm.Ended{Reply: []byte(m.reply + "\n")}, ctx.Err()
}

func reach(request attachRequest, token string) (net.Conn, error) {
	conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", itoa(request.Port)), 5*time.Second)
	if err == nil {
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		_, err = io.WriteString(conn, token+"\n")
	}
	return conn, err
}

func itoa(port uint16) string {
	data, _ := json.Marshal(port)
	return string(data)
}

func frame(conn net.Conn) (byte, string, error) {
	head := make([]byte, 3)
	if _, err := io.ReadFull(conn, head); err != nil {
		return 0, "", err
	}
	body := make([]byte, binary.BigEndian.Uint16(head[1:]))
	_, err := io.ReadFull(conn, body)
	return head[0], string(body), err
}

func claudeVolume(t *testing.T, c LocalClaude) string {
	t.Helper()
	volume, err := c.claude(Recipe{}).volume()
	if err != nil {
		t.Fatal(err)
	}
	return volume
}

func localClaude(t *testing.T, machine *claudeMachine, log io.Writer) LocalClaude {
	t.Helper()
	basetest.NewEnv(t)
	pkg, err := filepath.Abs("../../../guildbotics")
	if err != nil {
		t.Fatal(err)
	}
	return LocalClaude{Home: t.TempDir(), Package: pkg, Contract: "claude-ai", Runtime: machine,
		Output: func(string) {}, Log: slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelDebug}))}
}

// The person signs in in the CLI's own screens. What is shown and typed there
// goes to nobody else: not to the process's output, which the runtime logs,
// nor to GuildBotics' own log.
func TestAPersonSignsInToClaudeInATerminalNobodyElseReads(t *testing.T) {
	var log bytes.Buffer
	who, machine := newPerson(), &claudeMachine{reply: "ready"}
	c := localClaude(t, machine, &log)
	if state, err := c.Status(t.Context()); err != nil || state != ClaudeNotSetUp || len(machine.boots) != 0 {
		t.Fatalf("before any login: %q %v, %d boots", state, err, len(machine.boots))
	}
	machine.dialogue = func(_ context.Context, request attachRequest) error {
		if request.Host != "host.microsandbox.internal" || request.Columns != 80 || request.Rows != 24 {
			t.Errorf("request %+v", request)
		}
		// Whoever does not know the token gets no terminal.
		other, err := reach(request, strings.Repeat("x", len(request.Token)))
		if err != nil {
			return err
		}
		if n, err := other.Read(make([]byte, 1)); n != 0 || err == nil {
			t.Error("a stranger was answered")
		}
		other.Close()
		conn, err := reach(request, request.Token)
		if err != nil {
			return err
		}
		defer conn.Close()
		if _, err := io.WriteString(conn, "Open "+loginLink); err != nil {
			return err
		}
		who.typed <- []byte(loginCode)
		if kind, body, err := frame(conn); err != nil || kind != frameInput || body != loginCode {
			t.Errorf("typed %d %q %v", kind, body, err)
		}
		// A second login of the machine is refused while this one runs.
		if _, err := c.Login(t.Context(), newPerson()); err == nil || !strings.Contains(err.Error(), "Another terminal") {
			t.Errorf("a second login: %v", err)
		}
		who.mu.Lock()
		who.columns = 120
		who.mu.Unlock()
		if kind, body, err := frame(conn); err != nil || kind != frameSize || body != "\x00\x18\x00\x78" {
			t.Errorf("resized %d %q %v", kind, body, err)
		}
		return nil
	}
	state, err := c.Login(t.Context(), who)
	if err != nil || state != ClaudeReady {
		t.Fatalf("%q %v", state, err)
	}
	if shown := who.shown.String(); shown != "Open "+loginLink || who.raw != 0 {
		t.Errorf("shown %q, terminal left raw %d", shown, who.raw)
	}

	b, p := machine.boots[0], machine.runs[0]
	recorded, err := json.Marshal([]any{b.Mounts, b.Setup, b.Network, p.Argv, p.Env, string(p.Stdin), log.String()})
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{loginLink, loginCode} {
		if bytes.Contains(recorded, []byte(secret)) {
			t.Errorf("%s is recorded: %s", secret, recorded)
		}
	}
	// The microVM has the CLI's own state and the code, no work and nothing of
	// the machine's: the only port of the host is the terminal's.
	for _, mount := range b.Mounts {
		if mount.Host != "" && mount.Guest != CodeRoot || mount.Host != "" && !mount.Readonly {
			t.Errorf("mounts %+v", mount)
		}
	}
	if len(b.Network.HostPorts) != 1 || !slices.Contains(b.Network.Domains, "claude.ai") || b.User != claudeUser {
		t.Errorf("network %+v as %s", b.Network, b.User)
	}

	// Signing in again builds nothing and keeps the one disk.
	machine.dialogue = func(context.Context, attachRequest) error { return nil }
	disk := slices.Clone(machine.volumes)
	if state, err := c.Login(t.Context(), who); err != nil || state != ClaudeReady || machine.builds != 1 || !slices.Equal(machine.volumes, disk) || len(disk) != 1 {
		t.Errorf("again: %q %v, %d builds, disks %v then %v", state, err, machine.builds, disk, machine.volumes)
	}
}

// Only what the CLI says of the chosen contract is a login to work with, and a
// check neither signs in nor builds.
func TestTheStateOfAClaudeLoginIsWhatTheCLISays(t *testing.T) {
	machine := &claudeMachine{reply: "ready", dialogue: func(context.Context, attachRequest) error { return nil }}
	c := localClaude(t, machine, io.Discard)
	if _, err := c.Login(t.Context(), newPerson()); err != nil {
		t.Fatal(err)
	}
	// The runner builds its members' snapshots meanwhile, in the same home.
	building, err := base.TryLock(filepath.Join(SnapshotsDir(c.Home), vm.SnapshotBuildLock))
	if err != nil || building == nil {
		t.Fatal(err)
	}
	defer building.Release()
	for reply, want := range map[string]ClaudeState{
		"ready": ClaudeReady, "signed_out": ClaudeSignedOut, "other_contract": ClaudeOtherContract,
		"check_failed": ClaudeCheckFailed, "": ClaudeCheckFailed, "someone@example.com": ClaudeCheckFailed,
	} {
		machine.reply = reply
		if state, err := c.Status(t.Context()); err != nil || state != want {
			t.Errorf("%q: %q %v", reply, state, err)
		}
	}
	if last := machine.runs[len(machine.runs)-1]; len(last.Stdin) != 0 || !slices.Contains(last.Argv, "status") {
		t.Errorf("a check runs %v", last.Argv)
	}
	// An update of GuildBotics leaves the disk without its environment.
	if err := os.RemoveAll(ClaudeSnapshotsDir(c.Home)); err != nil {
		t.Fatal(err)
	}
	if state, err := c.Status(t.Context()); err != nil || state != ClaudePreparing || machine.builds != 1 {
		t.Errorf("without its environment: %q %v, %d builds", state, err, machine.builds)
	}
}

// Giving up ends the login and leaves what the machine had; only deleting
// removes the disk, and only the contract's.
func TestAClaudeLoginGivenUpLeavesTheMachineAsItWas(t *testing.T) {
	who := newPerson()
	machine := &claudeMachine{volumes: []string{"gb-claude-other", "gb-clones"}}
	c := localClaude(t, machine, io.Discard)
	machine.dialogue = func(ctx context.Context, request attachRequest) error {
		conn, err := reach(request, request.Token)
		if err != nil {
			return err
		}
		defer conn.Close()
		who.typed <- []byte{quitKey}
		<-ctx.Done()
		return ctx.Err()
	}
	_, err := c.Login(t.Context(), who)
	if failure, ok := errors.AsType[*vm.Failure](err); !ok || failure.Key != claudeKeys+"stopped" || who.raw != 0 {
		t.Fatalf("%v, terminal left raw %d", err, who.raw)
	}
	if len(machine.volumes) != 3 {
		t.Errorf("disks %v", machine.volumes)
	}
	// What the CLI did not finish, or a microVM that died, is none of the
	// states: a login from before stands.
	machine.dialogue = func(context.Context, attachRequest) error { return nil }
	for _, machine.reply = range []string{"unfinished", ""} {
		for name, attended := range map[string]func(context.Context, Terminal) (ClaudeState, error){"login": c.Login, "logout": c.Logout} {
			state, err := attended(t.Context(), who)
			if failure, ok := errors.AsType[*vm.Failure](err); !ok || failure.Key != claudeKeys+"stopped" || state != "" {
				t.Errorf("%s answered %q: %q %v", name, machine.reply, state, err)
			}
		}
	}
	runs := len(machine.runs)
	// The conversations kept with the login go with it, and so does the login a
	// Hub of an earlier version kept.
	machine.volumes = append(machine.volumes, claudeVolume(t, c)+"-conversations")
	c.Retired = filepath.Join(t.TempDir(), "claude")
	if err := os.MkdirAll(filepath.Join(c.Retired, "kept"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(t.Context()); err != nil || !slices.Equal(machine.volumes, []string{"gb-claude-other", "gb-clones"}) {
		t.Errorf("deleted: %v, disks %v", err, machine.volumes)
	}
	if _, err := os.Stat(c.Retired); !os.IsNotExist(err) {
		t.Errorf("the retired login is left: %v", err)
	}
	if left, err := filepath.Glob(filepath.Join(ClaudeSnapshotsDir(c.Home), "guildbotics-*")); err != nil || len(left) != 0 {
		t.Errorf("deleted, and left %v %v", left, err)
	}
	if state, err := c.Logout(t.Context(), who); err != nil || state != ClaudeNotSetUp || len(machine.runs) != runs {
		t.Errorf("nothing to log out of: %q %v", state, err)
	}
}
