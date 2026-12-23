//go:build windows && amd64

package native

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	hcs "github.com/Microsoft/hcsshim"
	"github.com/Microsoft/hcsshim/hcn"
	"github.com/google/uuid"
	"golang.org/x/sys/windows"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/runner/ci"
)

const owner = "GuildBotics"
const attemptPrefix = "gbci-"

type windowsHost struct {
	windowsSystem
	networkErr     atomic.Pointer[error]
	recoveryMu     sync.Mutex
	home, language string
	log            *slog.Logger
}

func Host(root, _, language string, log *slog.Logger) Executor {
	dir := WindowsHome(root)
	return &HyperV{Home: dir, Language: language, Runtime: &windowsHost{home: dir, language: language, log: log, windowsSystem: systemAPI{}}}
}

func WindowsHome(data string) string { return filepath.Join(data, "native") }

// WindowsDataDir reads the task's configuration even outside its environment.
func WindowsDataDir(protected, language string) (string, error) {
	dir := filepath.Join(protected, "runner")
	config, err := ci.Load("", dir)
	if err != nil {
		return "", ci.RunnerError(err, language)
	}
	return config.Runner.Root(dir), nil
}

func ProtectedRoot() (string, error) {
	programs, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
	if err != nil {
		return "", err
	}
	return filepath.Join(programs, "GuildBotics", "WindowsCI"), nil
}

func WindowsIdentity() (root string, installed, elevated bool, err error) {
	elevated = windows.GetCurrentProcessToken().IsElevated()
	root, err = ProtectedRoot()
	if err != nil {
		return "", false, elevated, err
	}
	exe, err := os.Executable()
	return root, strings.EqualFold(exe, filepath.Join(root, "bin", "guildbotics.exe")), elevated, err
}

var (
	windowsIdentity = WindowsIdentity
	layerIDToGUID   = hcs.NameToGuid
	listContainers  = hcs.GetContainers
)

func (systemAPI) authorized(home, language string) error {
	protected, installed, elevated, err := windowsIdentity()
	if err != nil {
		return err
	}
	if !installed || !elevated {
		return errors.New(base.T(language, "cli.server.runner_windows_setup"))
	}
	data, err := WindowsDataDir(protected, language)
	if err != nil {
		return err
	}
	if !strings.EqualFold(home, WindowsHome(data)) {
		return errors.New(base.T(language, "cli.server.runner_windows_setup"))
	}
	return nil
}

// Each registered directory contains the imported layers, newest first in
// layers.json. Only local identifiers are accepted, never arbitrary paths.
func (w *windowsHost) layers(digest string) ([]hcs.Layer, string, error) {
	if err := w.authorized(w.home, w.language); err != nil {
		return nil, "", err
	}
	bad := errors.New(base.T(w.language, "cli.server.runner_windows_image", "image", digest, "path", w.home))
	if !ci.ValidDigest(digest) {
		return nil, "", bad
	}
	dir := filepath.Join(w.home, imageVM(digest))
	return registeredLayers(dir, bad, layerIDToGUID)
}

type layerGUID func(string) (hcs.GUID, error)

func registeredLayers(dir string, bad error, resolve layerGUID) ([]hcs.Layer, string, error) {
	data, err := os.ReadFile(filepath.Join(dir, "layers.json"))
	if err != nil {
		return nil, "", err
	}
	var ids []string
	if err := base.DecodeJSON(data, &ids); err != nil {
		return nil, "", err
	}
	return importedLayers(dir, ids, bad, resolve)
}
func importedLayers(dir string, ids []string, bad error, resolve layerGUID) ([]hcs.Layer, string, error) {
	var layers []hcs.Layer
	var utility string
	for _, id := range ids {
		if !ci.ValidDigest("sha256:" + id) {
			return nil, "", bad
		}
		path := filepath.Join(dir, id)
		info, err := os.Lstat(path)
		if err != nil {
			return nil, "", err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return nil, "", bad
		}
		guid, err := resolve(id)
		if err != nil {
			return nil, "", err
		}
		layers = append(layers, hcs.Layer{ID: guid.ToString(), Path: path})
		if utility == "" {
			p := filepath.Join(path, "UtilityVM")
			if info, err := os.Stat(p); err == nil && info.IsDir() {
				utility = p
			}
		}
	}
	if utility == "" {
		return nil, "", bad
	}
	return layers, utility, nil
}

func (w *windowsHost) Check(digest string) error {
	_, _, err := w.layers(digest)
	if err != nil {
		return err
	}
	_, err = listContainers(hcs.ComputeSystemQuery{Owners: []string{owner}})
	return err
}

type attemptSystem interface {
	containers(hcs.ComputeSystemQuery) ([]hcs.ContainerProperties, error)
	endpointByName(string) (*hcn.HostComputeEndpoint, error)
	deleteEndpoint(*hcn.HostComputeEndpoint) error
	destroyLayer(hcs.DriverInfo, string) error
}

func (systemAPI) containers(q hcs.ComputeSystemQuery) ([]hcs.ContainerProperties, error) {
	return hcs.GetContainers(q)
}
func (systemAPI) endpointByName(name string) (*hcn.HostComputeEndpoint, error) {
	return hcn.GetEndpointByName(name)
}
func (systemAPI) deleteEndpoint(ep *hcn.HostComputeEndpoint) error { return ep.Delete() }
func (systemAPI) destroyLayer(driver hcs.DriverInfo, name string) error {
	return hcs.DestroyLayer(driver, name)
}

func (systemAPI) scratch(driver hcs.DriverInfo, name string, parents []string) error {
	return hcs.CreateScratchLayer(driver, name, "", parents)
}
func (systemAPI) container(name string, cfg *hcs.ContainerConfig) (hcs.Container, error) {
	return hcs.CreateContainer(name, cfg)
}

type containerGuest struct {
	api      attemptSystem
	system   hcs.Container
	driver   hcs.DriverInfo
	name     string
	endpoint *hcn.HostComputeEndpoint
}

func (w *windowsHost) driver() hcs.DriverInfo {
	return hcs.DriverInfo{HomeDir: filepath.Join(w.home, "jobs")}
}

func (w *windowsHost) Start(ctx context.Context, spec ContainerSpec) (guest Guest, err error) {
	layers, utility, err := w.layers(spec.Digest)
	if err != nil {
		return nil, err
	}
	return w.start(ctx, spec, layers, utility)
}
func (w *windowsHost) start(ctx context.Context, spec ContainerSpec, layers []hcs.Layer, utility string) (guest Guest, err error) {
	g := &containerGuest{api: w.windowsSystem, name: attemptPrefix + uuid.NewString(), driver: w.driver()}
	if err = os.MkdirAll(g.driver.HomeDir, 0700); err != nil {
		return nil, err
	}
	var parents []string
	for _, layer := range layers {
		parents = append(parents, layer.Path)
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, g.Close())
		}
	}()
	if err = w.scratch(g.driver, g.name, parents); err != nil {
		return nil, err
	}
	cfg := hcs.ContainerConfig{
		SystemType: "Container", Name: g.name, Owner: owner, Layers: layers,
		LayerFolderPath: filepath.Join(g.driver.HomeDir, g.name),
		HvPartition:     true, HvRuntime: &hcs.HvRuntime{ImagePath: utility},
		ProcessorCount: spec.CPUs, MemoryMaximumInMB: int64(spec.MemoryMiB),
		TerminateOnLastHandleClosed: true,
	}
	if spec.Network {
		if g.endpoint, err = w.endpoint(ctx, g.name); err != nil {
			return nil, err
		}
		cfg.EndpointList = []string{g.endpoint.Id}
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	if g.system, err = w.container(g.name, &cfg); err != nil {
		return nil, err
	}
	if err = g.system.Start(); err != nil {
		return nil, err
	}
	if spec.Network {
		if err = w.verifyGateway(ctx, g); err != nil {
			return nil, w.blockNetwork(ctx, w.problem("isolation", err))
		}
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	return g, nil
}

func (g *containerGuest) Close() error {
	if g.system != nil {
		err := g.system.Terminate()
		if hcs.IsPending(err) || err == nil {
			err = g.system.WaitTimeout(30 * time.Second)
		}
		closed := g.system.Close()
		if err != nil && !hcs.IsAlreadyStopped(err) && !hcs.IsNotExist(err) {
			return errors.Join(err, closed)
		}
		if closed != nil {
			return closed
		}
	}
	if g.endpoint != nil {
		if err := g.api.deleteEndpoint(g.endpoint); err != nil && !hcn.IsNotFoundError(err) {
			return err
		}
	}
	if _, err := os.Stat(filepath.Join(g.driver.HomeDir, g.name)); os.IsNotExist(err) {
		return nil
	}
	return g.api.destroyLayer(g.driver, g.name)
}

// Sweep runs under the runner lock. Never terminate an active container,
// nor remove an endpoint outside the configured private network.
func (w *windowsHost) Sweep(ctx context.Context) {
	if w.authorized(w.home, w.language) != nil {
		return
	}
	if err := w.recoverNetwork(ctx); errors.Is(err, context.DeadlineExceeded) && w.log != nil {
		w.log.Warn(err.Error())
	}
	driver := w.driver()
	entries, err := os.ReadDir(driver.HomeDir)
	if os.IsNotExist(err) {
		return
	}
	if err != nil {
		w.log.Warn(err.Error())
		return
	}
	for _, entry := range entries {
		if ctx.Err() != nil {
			return
		}
		name := entry.Name()
		id, ok := strings.CutPrefix(name, attemptPrefix)
		if !ok || !entry.IsDir() || len(id) != 36 || uuid.Validate(id) != nil {
			continue
		}
		live, err := w.containers(hcs.ComputeSystemQuery{IDs: []string{name}})
		if err != nil || len(live) != 0 {
			continue
		}
		ep, err := w.endpointByName(name)
		if err != nil && !hcn.IsNotFoundError(err) {
			w.log.Warn(err.Error())
			continue
		}
		if ep != nil {
			network, err := w.network()
			if err != nil || !strings.EqualFold(ep.HostComputeNetwork, network.Id) || ep.HostComputeNamespace != "" {
				continue
			}
		}
		g := containerGuest{api: w.windowsSystem, driver: driver, name: name, endpoint: ep}
		if err := g.Close(); err != nil {
			w.log.Warn(err.Error())
		}
	}
}

func (g *containerGuest) Exec(ctx context.Context, args []string, env map[string]string, in io.Reader, out, stderr io.Writer) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	cfg := hcs.ProcessConfig{User: "ContainerUser", WorkingDirectory: `C:\`, CommandLine: windows.ComposeCommandLine(args), Environment: env,
		CreateStdInPipe: in != nil, CreateStdOutPipe: true, CreateStdErrPipe: true}
	p, err := g.system.CreateProcess(&cfg)
	if err != nil {
		return 0, err
	}
	defer p.Close()
	stdin, stdout, errout, err := p.Stdio()
	if err != nil {
		return 0, err
	}
	defer stdout.Close()
	defer errout.Close()
	cancel := context.AfterFunc(ctx, func() { _ = g.system.Terminate() })
	defer cancel()
	results := make(chan error, 3)
	pump := func(dst io.Writer, src io.Reader) {
		_, err := io.Copy(dst, src)
		if err != nil {
			_ = g.system.Terminate()
		}
		results <- err
	}
	go pump(out, stdout)
	go pump(stderr, errout)
	if in != nil {
		go func() {
			_, err := io.Copy(stdin, in)
			_ = stdin.Close()
			_ = p.CloseStdin()
			results <- err
		}()
	} else {
		results <- nil
	}
	err = p.Wait()
	for range 3 {
		err = errors.Join(err, <-results)
	}
	if err != nil {
		return 0, err
	}
	return p.ExitCode()
}
