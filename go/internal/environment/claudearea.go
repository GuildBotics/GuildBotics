package environment

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/vm"
	"guildbotics/go/internal/wire"
)

//go:embed claudearea.sh
var areaScript string

type claudeBootKey struct {
	snapshot, login        string
	network                vm.Network
	slots, memory, logical uint32
	cpus                   uint8
}

type sharedClaude struct {
	execution
	stop     func()
	key      claudeBootKey
	exchange string
	folders  string
	ports    []*forwardPort
	busy     []bool
	active   *base.FileLock
	broken   bool
}

// Admission is serialized separately from release. An incompatible request
// keeps its turn while existing users leave, including across CLI processes.
type claudePool struct {
	readings claudeReadings
	admit    chan struct{}
	mu       sync.Mutex
	changed  chan struct{}
	live     *sharedClaude
}

var claudePools sync.Map

type claudeArea struct {
	execution
	loginID string
	pool    *claudePool
	index   int
	id      string
	outputs [][2]string
}

func (g MicroVM) join(ctx context.Context, e *Entry) (*claudeArea, error) {
	home := g.Runtime.Home()
	value, _ := claudePools.LoadOrStore(home, &claudePool{admit: make(chan struct{}, 1), changed: make(chan struct{})})
	pool := value.(*claudePool)
	return pool.enter(ctx, home, e, func(login string, b vm.Boot) (execution, func(), error) {
		b.Log = g.Log
		if err := g.retireConversations(ctx, login); err != nil {
			return nil, nil, err
		}
		m, err := g.Runtime.Boot(ctx, b)
		if err != nil {
			return nil, nil, err
		}
		return m, m.Close, nil
	})
}

type startClaude func(string, vm.Boot) (execution, func(), error)

func (pool *claudePool) enter(ctx context.Context, home string, e *Entry, start startClaude) (*claudeArea, error) {
	if err := e.Claude.Apply(&e.Boot, &e.Process); err != nil {
		return nil, err
	}
	b := e.Boot
	login, err := e.Claude.volume()
	if err != nil {
		return nil, err
	}
	key := claudeBootKey{b.Snapshot, login, b.Network, max(1, e.Claude.Slots), b.MemoryMiB, e.Claude.LogicalCPUs, b.CPUs}
	key.network.HostPorts = nil
	select {
	case pool.admit <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-pool.admit }()
	gate, err := waitClaudeLock(ctx, home, "claude-login.lock")
	if err != nil {
		return nil, err
	}
	defer gate.Release()
	state, err := ReadClaudeLogin(home, e.Claude.Contract)
	if err != nil {
		return nil, err
	}
	if state.State != ClaudeReady {
		return nil, ClaudeUnready{{Machine: "local", State: state.State}}
	}
	pool.mu.Lock()
	defer pool.mu.Unlock()
	for pool.live != nil {
		s := pool.live
		if !s.broken && reflect.DeepEqual(key, s.key) && len(b.Network.HostPorts) <= len(s.ports)/len(s.busy) && slices.Contains(s.busy, false) {
			break
		}
		changed := pool.changed
		pool.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
		}
		pool.mu.Lock()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	if pool.live == nil {
		pool.live, err = key.boot(ctx, home, len(b.Network.HostPorts), start)
		if err != nil {
			return nil, err
		}
	}
	s := pool.live
	index := slices.Index(s.busy, false)
	s.busy[index] = true
	a := &claudeArea{loginID: state.ID, execution: s.execution, pool: pool, index: index, id: rand.Text()}
	if err := a.prepare(ctx, s, e); err != nil {
		a.release()
		return nil, err
	}
	return a, nil
}

func (k claudeBootKey) boot(ctx context.Context, home string, ports int, start startClaude) (out *sharedClaude, err error) {
	if k.slots > 64 || k.memory == 0 || k.cpus == 0 || k.slots > math.MaxUint32/k.memory {
		return nil, errors.New("invalid Claude VM size")
	}
	active, err := waitClaudeLock(ctx, home, "claude-active.lock")
	if err != nil {
		return nil, err
	}
	s := &sharedClaude{folders: filepath.Join(home, "claude-folders", k.login), key: k, active: active, busy: make([]bool, k.slots)}
	defer func() {
		if err != nil {
			s.close()
		}
	}()
	root := filepath.Join(home, "claude-exchange")
	if err = os.RemoveAll(root); err != nil {
		return nil, err
	}
	if err = os.MkdirAll(root, 0700); err != nil {
		return nil, err
	}
	s.exchange, err = os.MkdirTemp(root, "boot-")
	if err != nil {
		return nil, err
	}
	n := k.network
	for range int(k.slots) * max(ports, 2) {
		port, err := newForwardPort()
		if err != nil {
			return nil, err
		}
		s.ports = append(s.ports, port)
		n.HostPorts = append(n.HostPorts, port.number())
	}
	cpus := uint32(k.cpus) * k.slots
	if k.logical != 0 {
		cpus = min(cpus, k.logical)
	}
	b := vm.Boot{User: "root", Snapshot: k.snapshot, CPUs: uint8(min(cpus, 255)), MemoryMiB: k.memory * k.slots, Network: n,
		Mounts: []vm.Mount{
			{Guest: "/exchange", Host: s.exchange},
			{Guest: "/works", Volume: k.login + "-works", QuotaMiB: CloneVolumeMiB},
			{Guest: "/login", Volume: k.login, QuotaMiB: claudeVolumeMiB},
			{Guest: "/caches", Volume: k.login + "-cache", QuotaMiB: BuildCacheQuotaMiB},
		},
		Setup: []string{"sh", "-ec", areaScript, "sh", "boot", claudeLoginDir, claudeUser}}
	s.execution, s.stop, err = start(k.login, b)
	if err != nil {
		return nil, err
	}
	if err = s.collect(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *sharedClaude) close() {
	if s.stop != nil {
		s.stop()
	}
	for _, p := range s.ports {
		p.Close()
	}
	if s.exchange != "" {
		_ = os.RemoveAll(s.exchange)
	}
	s.active.Release()
}

func (a *claudeArea) prepare(ctx context.Context, s *sharedClaude, e *Entry) error {
	n := len(s.ports) / len(s.busy)
	routes := map[string]string{}
	for i, target := range e.Boot.Network.HostPorts {
		port := s.ports[a.index*n+i]
		local := target
		if len(e.RelayPorts) > 0 {
			local = e.RelayPorts[i]
		}
		port.target.Store(uint32(local))
		routes[strconv.Itoa(int(target))] = strconv.Itoa(int(port.number()))
	}
	const window = "GUILDBOTICS_HOST_URL"
	e.Process.Env[window] = routedURL(e.Process.Env[window], routes)
	e.Process.Env["GUILDBOTICS_CLAUDE_MCP_URL"] = strings.TrimSuffix(e.Process.Env[window], "/host") + "/mcp"
	id := a.id
	exchange := filepath.Join(s.exchange, id)
	if err := os.Mkdir(exchange, 0700); err != nil {
		return err
	}
	args := []string{"sh", "-ec", areaScript, "sh", "make", id, strconv.Itoa(int(e.Boot.MemoryMiB)), strconv.Itoa(int(e.Boot.CPUs)), strconv.Itoa(a.index), GuestHome, claudeLoginDir, claudeUser}
	for i, m := range e.Boot.Mounts {
		if m.Guest == claudeRoot {
			continue
		}
		leaf := strconv.Itoa(i)
		kind, src := "private", leaf
		switch {
		case m.Host != "":
			dir := filepath.Join(exchange, leaf)
			if err := copyWork(dir, m.Host); err != nil {
				return err
			}
			kind = "ro"
			if !m.Readonly {
				kind = "rw"
				a.outputs = append(a.outputs, [2]string{dir, m.Host})
			}
			if m.Guest == resolvedDir {
				file := filepath.Join(dir, "resolved.json")
				data, err := os.ReadFile(file)
				if err != nil {
					return err
				}
				var resolved wire.ResolvedGuestJson
				if err = json.Unmarshal(data, &resolved); err != nil {
					return err
				}
				for name, url := range resolved.InferenceUrls {
					resolved.InferenceUrls[name] = routedURL(url, routes)
				}
				if data, err = json.Marshal(resolved); err != nil {
					return err
				}
				if err = os.WriteFile(file, data, 0600); err != nil {
					return err
				}
			}
		case m.Volume != "":
			kind, src = "keep", VolumeKey(m.Volume)
			if strings.HasPrefix(m.Volume, BuildCacheVolumePrefix) || strings.HasPrefix(m.Volume, CloneVolumePrefix) {
				if err := s.track(ctx, m.Volume); err != nil {
					return err
				}
			}
			if strings.HasPrefix(m.Volume, BuildCacheVolumePrefix) {
				kind = "cache"
			}
		}
		args = append(args, kind, src, m.Guest)
	}
	if _, err := a.Capture(ctx, args, nil, nil, setupLimit); err != nil {
		return err
	}
	_, err := a.Capture(ctx, slices.Concat([]string{"nsenter", "--mount=/run/areas/" + id}, e.Boot.Setup), nil, nil, setupLimit)
	return err
}

func (a *claudeArea) command(action, cwd string, argv []string) []string {
	return slices.Concat([]string{"sh", "-ec", areaScript, "sh", action, a.id, claudeUser, cwd}, argv)
}

func (a *claudeArea) Exec(ctx context.Context, p vm.Process, stop vm.Stop) (vm.Ended, error) {
	p.Argv, p.Cwd = a.command("enter", p.Cwd, p.Argv), "/"
	result, err := a.execution.Exec(ctx, p, stop)
	for _, pair := range a.outputs {
		if copyErr := replaceWork(pair[1], pair[0]); copyErr != nil {
			err = errors.Join(err, copyErr)
		}
	}
	return result, err
}

func (a *claudeArea) RunGuest(ctx context.Context, p vm.GuestProcess, env map[string]string, deadline time.Time, cancelled <-chan struct{}) (vm.Output, error) {
	p.Argv, p.Cwd = a.command("enter", p.Cwd, slices.Concat(claudeWithin, p.Argv)), "/"
	return a.execution.RunGuest(ctx, p, env, deadline, cancelled)
}

func (a *claudeArea) Metrics(ctx context.Context) (vm.Metrics, error) {
	data, err := a.Capture(ctx, []string{"sh", "-ec", areaScript, "sh", "usage", a.id}, nil, nil, setupLimit)
	if err != nil {
		return vm.Metrics{}, err
	}
	var usec, peak uint64
	_, err = fmt.Sscan(string(data), &usec, &peak)
	return vm.Metrics{GuestReports: true, GuestBytes: peak, VCPUTimeNs: usec * 1000}, err
}

func (a *claudeArea) close() {
	a.pool.mu.Lock()
	defer a.pool.mu.Unlock()
	a.release()
}

func (a *claudeArea) release() {
	pool := a.pool
	s := pool.live
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := a.Capture(ctx, []string{"sh", "-ec", areaScript, "sh", "stop", a.id}, nil, nil, setupLimit); err != nil {
		s.broken = true
	}
	if err := s.collect(ctx); err != nil {
		s.broken = true
	}
	n := len(s.ports) / len(s.busy)
	for _, p := range s.ports[a.index*n : (a.index+1)*n] {
		p.target.Store(0)
	}
	s.busy[a.index] = false
	if !slices.Contains(s.busy, true) {
		s.close()
		pool.live = nil
	}
	close(pool.changed)
	pool.changed = make(chan struct{})
}

// Sockets and FIFOs belong to the processes that created them.
type workFiles struct{ fs.ReadLinkFS }

func (w workFiles) ReadDir(name string) ([]fs.DirEntry, error) {
	entries, err := fs.ReadDir(w.ReadLinkFS, name)
	return slices.DeleteFunc(entries, func(e fs.DirEntry) bool {
		return !e.IsDir() && !e.Type().IsRegular() && e.Type() != fs.ModeSymlink
	}), err
}

func copyWork(dst, src string) error {
	root, err := os.OpenRoot(src)
	if err != nil {
		return err
	}
	defer root.Close()
	return os.CopyFS(dst, workFiles{root.FS().(fs.ReadLinkFS)})
}

// The run lease excludes readers. Never merge into a tree containing links
// left by a previous attempt, or mutate the VM's live exchange from the host.
func replaceWork(dst, src string) error {
	next, old := dst+".next", dst+".previous"
	for _, path := range []string{next, old} {
		if err := os.RemoveAll(path); err != nil {
			return err
		}
	}
	if err := os.Mkdir(next, 0700); err != nil {
		return err
	}
	defer os.RemoveAll(next)
	if err := copyWork(next, src); err != nil {
		return err
	}
	if err := os.Rename(dst, old); err != nil {
		return err
	}
	if err := os.Rename(next, dst); err != nil {
		return errors.Join(err, os.Rename(old, dst))
	}
	return os.RemoveAll(old)
}
