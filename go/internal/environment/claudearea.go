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

type bootKey struct {
	snapshot, login, workspace string
	network                    vm.Network
	slots, memory, logical     uint32
	cpus                       uint8
}

type sharedVM struct {
	execution
	stop     func()
	key      bootKey
	exchange string
	folders  string
	ports    []*forwardPort
	busy     []bool
	active   *base.FileLock
	broken   bool
}

// Admission is serialized separately from release. An incompatible request
// keeps its turn while existing users leave, including across CLI processes.
type machinePool struct {
	readings claudeReadings
	admit    chan struct{}
	mu       sync.Mutex
	changed  chan struct{}
	live     *sharedVM
}

var machinePools sync.Map

type workArea struct {
	execution
	loginID  string
	isolated bool
	pool     *machinePool
	index    int
	id       string
	outputs  [][2]string
}

func (g MicroVM) join(ctx context.Context, e *Entry) (*workArea, error) {
	home := g.Runtime.Home()
	key := home
	if e.Claude == nil {
		if e.WorkspaceKey == "" {
			return nil, errInvalidPath
		}
		key = filepath.Join(home, "workspaces", VolumeKey(e.WorkspaceKey))
	}
	pool := poolFor(key)
	return pool.enter(ctx, home, e, func(login string, b vm.Boot) (execution, func(), error) {
		b.Log = g.Log
		if login != "" {
			if err := g.retireConversations(ctx, login); err != nil {
				return nil, nil, err
			}
		}
		m, err := g.Runtime.Boot(ctx, b)
		if err != nil {
			return nil, nil, err
		}
		return m, m.Close, nil
	})
}

func poolFor(key string) *machinePool {
	value, _ := machinePools.LoadOrStore(key, &machinePool{admit: make(chan struct{}, 1), changed: make(chan struct{})})
	return value.(*machinePool)
}

type startMachine func(string, vm.Boot) (execution, func(), error)

func (pool *machinePool) enter(ctx context.Context, home string, e *Entry, start startMachine) (*workArea, error) {
	var err error
	var state ClaudeLogin
	var login, workspace string
	if e.Claude != nil {
		defer pool.readings.admitting()()
		if err = e.Claude.Apply(&e.Boot, &e.Process); err != nil {
			return nil, err
		}
		login, err = e.Claude.volume()
		if err != nil {
			return nil, err
		}
		e.Slots, e.LogicalCPUs = e.Claude.Slots, e.Claude.LogicalCPUs
	} else {
		workspace = workspacePrefix + VolumeKey(e.WorkspaceKey)
	}
	b := e.Boot
	key := bootKey{b.Snapshot, login, workspace, b.Network, max(1, e.Slots), b.MemoryMiB, e.LogicalCPUs, b.CPUs}
	key.network.HostPorts = nil
	select {
	case pool.admit <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-pool.admit }()
	if e.Claude != nil {
		gate, err := waitClaudeLock(ctx, home, "claude-login.lock")
		if err != nil {
			return nil, err
		}
		defer gate.Release()
		state, err = ReadClaudeLogin(home, e.Claude.Contract)
		if err != nil {
			return nil, err
		}
		if state.State != ClaudeReady {
			return nil, ClaudeUnready{{Machine: "local", State: state.State}}
		}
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
	a := &workArea{isolated: e.Claude == nil, loginID: state.ID, execution: s.execution, pool: pool, index: index, id: rand.Text()}
	if err := a.prepare(ctx, s, e); err != nil {
		a.release()
		return nil, err
	}
	if !a.isolated {
		pool.readings.add(a)
	}
	return a, nil
}

func (k bootKey) boot(ctx context.Context, home string, ports int, start startMachine) (out *sharedVM, err error) {
	if k.slots > 64 || k.memory == 0 || k.cpus == 0 || k.slots > math.MaxUint32/k.memory {
		return nil, errors.New("invalid shared VM size")
	}
	disk, scope := k.login, "claude"
	if k.workspace != "" {
		disk, scope = k.workspace, k.workspace
	}
	active, err := waitClaudeLock(ctx, home, scope+"-active.lock")
	if err != nil {
		return nil, err
	}
	s := &sharedVM{folders: filepath.Join(home, "claude-folders", disk), key: k, active: active, busy: make([]bool, k.slots)}
	defer func() {
		if err != nil {
			s.close()
		}
	}()
	root := filepath.Join(home, scope+"-exchange")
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
	// Reserve room for the window and additional gateways on later entries.
	for range int(k.slots) * max(ports, 8) {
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
			{Guest: "/works", Volume: disk + "-works", QuotaMiB: WorkDiskMiB},
			{Guest: "/caches", Volume: disk + "-cache", QuotaMiB: BuildCacheQuotaMiB},
		},
		Setup: []string{"sh", "-ec", areaScript, "sh", "boot", claudeLoginDir, claudeUser}}
	if k.login != "" {
		b.Mounts = append(b.Mounts, vm.Mount{Guest: "/login", Volume: k.login, QuotaMiB: claudeVolumeMiB})
	} else {
		b.Setup[5] = ""
	}
	s.execution, s.stop, err = start(k.login, b)
	if err != nil {
		return nil, err
	}
	if err = s.collect(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *sharedVM) close() {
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

func (a *workArea) prepare(ctx context.Context, s *sharedVM, e *Entry) error {
	n := len(s.ports) / len(s.busy)
	routes := map[string]string{}
	var forwards []string
	for i, target := range e.Boot.Network.HostPorts {
		port := s.ports[a.index*n+i]
		local := target
		if len(e.RelayPorts) > 0 {
			local = e.RelayPorts[i]
		}
		port.target.Store(uint32(local))
		if a.isolated {
			forwards = append(forwards, fmt.Sprintf("%d:%d", target, port.number()))
		} else {
			routes[strconv.Itoa(int(target))] = strconv.Itoa(int(port.number()))
		}
	}
	if !a.isolated {
		const window = "GUILDBOTICS_HOST_URL"
		e.Process.Env[window] = routedURL(e.Process.Env[window], routes)
		e.Process.Env["GUILDBOTICS_CLAUDE_MCP_URL"] = strings.TrimSuffix(e.Process.Env[window], "/host") + "/mcp"
	}
	id := a.id
	exchange := filepath.Join(s.exchange, id)
	if err := os.Mkdir(exchange, 0700); err != nil {
		return err
	}
	login, user := claudeLoginDir, claudeUser
	if a.isolated {
		login, user = "", "root"
	}
	args := []string{"sh", "-ec", areaScript, "sh", "make", id, strconv.Itoa(int(e.Boot.MemoryMiB)), strconv.Itoa(int(e.Boot.CPUs)), strconv.Itoa(a.index), GuestHome, login, user}
	for i, m := range e.Boot.Mounts {
		if !a.isolated && m.Guest == claudeRoot {
			continue
		}
		leaf := strconv.Itoa(i)
		kind, src := "private", leaf
		switch {
		case m.Host != "":
			dir := filepath.Join(exchange, leaf)
			if err := copyMount(dir, m.Host); err != nil {
				return err
			}
			kind = "ro"
			if !m.Readonly {
				kind = "rw"
				if e.Processes != nil {
					e.Processes.live.Store(m.Host, dir)
				}
				if e.LiveMount != nil {
					e.LiveMount(m.Host, dir)
				}
				a.outputs = append(a.outputs, [2]string{dir, m.Host})
			}
			if !a.isolated && m.Guest == resolvedDir {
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
		case m.Folder != "":
			kind, src = "keep", VolumeKey(m.Folder)
			if err := s.track(ctx, m.Folder); err != nil {
				return err
			}
			if strings.HasPrefix(m.Folder, CacheFolderPrefix) {
				kind = "cache"
			}
		}
		args = append(args, kind, src, m.Guest)
	}
	if _, err := a.Capture(ctx, args, nil, nil, setupLimit); err != nil {
		return err
	}
	if a.isolated {
		cmd := []string{"sh", "-ec", areaScript, "sh", "network", id, strconv.FormatBool(e.ReadOnly), areaHelper}
		_, err := a.Capture(ctx, append(cmd, forwards...), nil, nil, setupLimit)
		return err
	}
	_, err := a.Capture(ctx, slices.Concat([]string{"nsenter", "--mount=/run/areas/" + id}, e.Boot.Setup), nil, nil, setupLimit)
	return err
}

func (a *workArea) command(action, cwd string, argv []string) []string {
	if a.isolated {
		return slices.Concat([]string{"/opt/guildbotics/venv/bin/python", "-I", "-c", areaHelper, "enter", a.id, cwd}, argv)
	}
	return slices.Concat([]string{"sh", "-ec", areaScript, "sh", action, a.id, claudeUser, cwd}, argv)
}

func (a *workArea) Exec(ctx context.Context, p vm.Process, stop vm.Stop) (vm.Ended, error) {
	p.Argv, p.Cwd = a.command("enter", p.Cwd, p.Argv), "/"
	result, err := a.execution.Exec(ctx, p, stop)
	for _, pair := range a.outputs {
		if copyErr := replaceWork(pair[1], pair[0]); copyErr != nil {
			err = errors.Join(err, copyErr)
		}
	}
	return result, err
}

func (a *workArea) RunGuest(ctx context.Context, p vm.GuestProcess, env map[string]string, deadline time.Time, cancelled <-chan struct{}) (vm.Output, error) {
	if !a.isolated {
		p.Argv = slices.Concat(claudeWithin, p.Argv)
	}
	p.Argv, p.Cwd = a.command("enter", p.Cwd, p.Argv), "/"
	return a.execution.RunGuest(ctx, p, env, deadline, cancelled)
}

func (a *workArea) Metrics(ctx context.Context) (vm.Metrics, error) {
	data, err := a.Capture(ctx, []string{"sh", "-ec", areaScript, "sh", "usage", a.id}, nil, nil, setupLimit)
	if err != nil {
		return vm.Metrics{}, err
	}
	var usec, peak uint64
	_, err = fmt.Sscan(string(data), &usec, &peak)
	return vm.Metrics{GuestReports: true, GuestBytes: peak, VCPUTimeNs: usec * 1000}, err
}

func (a *workArea) close() {
	a.pool.mu.Lock()
	defer a.pool.mu.Unlock()
	a.release()
}

func (a *workArea) release() {
	pool := a.pool
	if !a.isolated {
		pool.readings.remove(a)
	}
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

//go:embed area.py
var areaHelper string

func copyMount(dst, src string) error {
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return copyWork(dst, src)
	}
	if !info.Mode().IsRegular() {
		return errInvalidPath
	}
	data, ok, err := base.ReadHostFileIfPresent(src)
	if !ok && err == nil {
		return os.ErrNotExist
	}
	if err != nil {
		return err
	}
	return base.AtomicWriteMode(dst, data, 0600)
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
	if info, err := os.Lstat(dst); err != nil {
		return err
	} else if !info.IsDir() {
		return copyMount(dst, src)
	}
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
