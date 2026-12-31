// Package api is the server's HTTP API under /-/guildbotics/api, its
// screens, and the slot of the code host embedded on the same listener.
// Every request passes the Host and Origin checks first, every response gets
// the security headers, and every route is classified by the credential it
// admits.
package api

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"guildbotics/go/internal/config"
	env "guildbotics/go/internal/environment"
	"guildbotics/go/internal/integrations"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/server/ops/auth"
	"guildbotics/go/internal/server/ops/commands"
	"guildbotics/go/internal/server/ops/environment"
	"guildbotics/go/internal/server/ops/execution"
	memberops "guildbotics/go/internal/server/ops/member"
	"guildbotics/go/internal/server/ops/memberruns"
	"guildbotics/go/internal/server/ops/scheduler"
	"guildbotics/go/internal/server/ops/toollogin"
)

// Options are what the API serves.
type Options struct {
	SSH    auth.SSH
	Backup func(context.Context, string, bool) error
	Auth   *auth.Auth
	// Data is the machine's own records: <machine root>/data.
	Data string
	// IdentityRoot is the root of the members' identities, which every
	// workspace shares.
	IdentityRoot string
	// MachineName names this machine's identity when it is created.
	MachineName string
	// UI is the build of the screens (desktop/dist), or "" when this build
	// has none.
	UI string
	// InstanceID names this run of the server, so a screen sees a restart.
	InstanceID string
	// HubExecutable is the path of the running Hub binary.
	HubExecutable string
	// BuildClient builds and publishes this build's client for a system.
	BuildClient func(ctx context.Context, system string) error
	// Keychain holds the machine's key to its secret stores.
	Keychain config.Keychain
	// Workspace is the workspace selected at the start, or "".
	Workspace string
	// CodeHost says a code host is embedded on the listener: its routes
	// answer once AttachCodeHost is called, and its HookPaths, which its
	// Git hooks call with their own secret, skip the Host and Origin
	// checks.
	CodeHost  bool
	HookPaths []string
	// Commands runs the commands the API is asked to run.
	Commands *commands.Runner
	// Environment is the device's agent environment.
	Environment        *environment.Service
	ToolLogin          *toollogin.Service
	Logger             *slog.Logger
	Now                func() time.Time
	SchedulerTick      func(time.Duration) <-chan time.Time
	AttemptLimit       int
	ChatAttemptLimit   int
	MemberTimeout      time.Duration
	ConfigWriteTimeout time.Duration
	MemberLocalTime    func() *time.Location
	ChatTransport      http.RoundTripper
	DiagnosticLog      string
	// MemberRuns is the Hub's member-run queue, which places each run on
	// the Hub's machine or a runner's once a code host is attached; nil
	// runs every one on the Hub's machine.
	MemberRuns *memberruns.Hub
}

// Selected is the workspace the server opened, if any, replaced whole when
// another is selected.
type Selected struct {
	Workspace string
}

// API is what every request of the server shares.
type API struct {
	ssh                    auth.SSH
	createBackup           func(context.Context, string, bool) error
	backupLock             sync.Mutex
	auth                   *auth.Auth
	data, identityRoot, ui string
	machineName            string
	instanceID             string
	keychain               config.Keychain
	codeHost               bool
	hookPaths              []string
	commands               *commands.Runner
	environment            *environment.Service
	toolLogin              *toollogin.Service
	memberTimeout          time.Duration
	configWriteTimeout     time.Duration
	memberLocalTime        func() *time.Location
	chatTransport          http.RoundTripper
	chatIdentities         integrations.ChatIdentities
	attemptLimit           int
	chatAttemptLimit       int
	boundary               *execution.Boundary
	memberRuns             *memberruns.Hub
	scheduler              *scheduler.Service
	healthMu               sync.Mutex
	debugMu                sync.Mutex
	diagnosticLevel        atomic.Int64
	logFilter              diagnosticFilter
	hubMu                  sync.Mutex
	hubPhase               *hubPhase
	hubUpdateDir           string
	clientBuilds           map[string]clientState
	buildClient            func(ctx context.Context, system string) error
	usageMu                sync.Mutex
	usage                  map[string]*usageProbe
	recorder               *observability.Recorder
	log                    *slog.Logger
	now                    func() time.Time
	selection              atomic.Pointer[Selected]
	codeHostHandler        atomic.Pointer[http.Handler]
	switching              sync.RWMutex
	storageAccess          sync.RWMutex
	// manual is the place of the one manual run that writes.
	manual commands.Slot
	// receipts are the runs clients asked for under IDs of their own.
	receipts commands.Receipts
	// watch, when set, is told of every event a run announces, in order.
	watch      atomic.Pointer[func(map[string]any)]
	Shutdown   *Shutdown
	Work       *Work
	MemberWork *Work
}

// New is the API of opts.
func New(opts Options) *API {
	a := &API{
		ssh:                opts.SSH,
		createBackup:       opts.Backup,
		auth:               opts.Auth,
		data:               opts.Data,
		identityRoot:       opts.IdentityRoot,
		machineName:        opts.MachineName,
		memberRuns:         opts.MemberRuns,
		ui:                 opts.UI,
		instanceID:         opts.InstanceID,
		keychain:           opts.Keychain,
		codeHost:           opts.CodeHost,
		hookPaths:          opts.HookPaths,
		commands:           opts.Commands,
		environment:        opts.Environment,
		toolLogin:          opts.ToolLogin,
		memberTimeout:      opts.MemberTimeout,
		configWriteTimeout: opts.ConfigWriteTimeout,
		attemptLimit:       opts.AttemptLimit,
		chatAttemptLimit:   opts.ChatAttemptLimit,
		memberLocalTime:    opts.MemberLocalTime,
		chatTransport:      opts.ChatTransport,
		usage:              make(map[string]*usageProbe),
		log:                opts.Logger,
		now:                opts.Now,
		Shutdown:           newShutdown(),
		Work:               newWork(),
		MemberWork:         newWork(),
		clientBuilds:       map[string]clientState{},
		buildClient:        opts.BuildClient,
	}
	if opts.HubExecutable == "" {
		opts.HubExecutable, _ = os.Executable()
	}
	a.hubUpdateDir = hubUpdateDirectory(opts.HubExecutable)
	if a.log == nil {
		a.log = slog.New(slog.DiscardHandler)
	}
	if a.memberTimeout <= 0 {
		a.memberTimeout = memberops.Timeout
	}
	if a.now == nil {
		a.now = time.Now
	}
	a.receipts.Now = a.now
	if a.toolLogin == nil && a.environment != nil {
		a.toolLogin = a.environment.ToolLogin(a.keychain)
	}
	if a.toolLogin != nil && opts.MemberRuns != nil {
		a.toolLogin.ClaudeMachines = func(readers bool) ([]env.ClaudeMachine, error) {
			return opts.MemberRuns.ClaudeMachines(a.toolLogin.Data, a.toolLogin.Package, readers)
		}
	}
	if a.attemptLimit < 1 {
		a.attemptLimit = scheduler.AttemptLimit("")
	}
	boundary := new(execution.Boundary)
	a.boundary = boundary
	a.scheduler = scheduler.New(boundary, a.now)
	if opts.SchedulerTick != nil {
		a.scheduler.Tick = opts.SchedulerTick
	}
	if a.commands != nil {
		commandRunner := *a.commands
		commandRunner.ToolLogin = a.toolLogin
		commandRunner.Boundary = boundary
		commandRunner.Keychain = a.keychain
		commandRunner.MemberHandler = a.memberHandler
		commandRunner.CodeHost = a.memberApp
		if opts.MemberRuns != nil {
			commandRunner.Placement = &memberruns.Placer{Hub: opts.MemberRuns, Destinations: boundary.Destinations, App: a.memberApp}
		}
		a.commands = &commandRunner
	}
	a.recorder = observability.NewRecorder(a.log)
	a.selection.Store(&Selected{Workspace: opts.Workspace})
	a.setDiagnosticLevel(a.debugSettings(opts.Workspace))
	a.logFilter = parseDiagnosticFilter(opts.DiagnosticLog)
	a.log = slog.New(diagnosticLog{a: a, output: a.log.Handler()})
	return a
}

// Selected is the workspace selected now.
func (a *API) Selected() Selected { return *a.selection.Load() }

// Keychain is the machine's keychain.
func (a *API) Keychain() config.Keychain { return a.keychain }

// Admit admits work for the selected workspace (a command, a member run,
// the service's start), which no switch of the workspace may overtake until
// release. False while a switch is under way.
func (a *API) Admit() (release func(), ok bool) {
	if !a.switching.TryRLock() {
		return nil, false
	}
	return a.switching.RUnlock, true
}

// Switch waits for the work admitted, then admits none until release: the
// selection changes only meanwhile.
func (a *API) Switch() (release func()) {
	a.switching.Lock()
	return a.switching.Unlock
}

// AttachCodeHost opens the embedded code host's routes, which answer 503
// until then.
func (a *API) AttachCodeHost(handler http.Handler) {
	if root := a.Selected().Workspace; root != "" {
		a.ensureCodeHostAgents(root, codeHostApp(handler))
	}
	a.codeHostHandler.Store(&handler)
}

// Shutdown is how far the server's stop has gone: asked to stop, then
// perhaps asked to cancel the work running rather than wait for it.
type Shutdown struct {
	stop, cancel         chan struct{}
	stopOnce, cancelOnce sync.Once
	interrupt            atomic.Bool
}

func newShutdown() *Shutdown {
	return &Shutdown{stop: make(chan struct{}), cancel: make(chan struct{})}
}

// Request asks the server to stop, waiting for its work or, with force,
// cancelling it.
func (s *Shutdown) Request(force bool) {
	if force {
		s.cancelOnce.Do(func() { close(s.cancel) })
	}
	s.stopOnce.Do(func() { close(s.stop) })
}

// InterruptPatrol asks restartable patrol work to save its turn and exit.
func (s *Shutdown) InterruptPatrol() { s.interrupt.Store(true) }

func (s *Shutdown) Interrupting() bool { return s.interrupt.Load() }

// Stopping is whether the server is stopping: it then refuses what would
// start more work for it to wait for.
func (s *Shutdown) Stopping() bool {
	select {
	case <-s.stop:
		return true
	default:
		return false
	}
}

// Stopped is closed once a stop is asked for.
func (s *Shutdown) Stopped() <-chan struct{} { return s.stop }

// Cancelled is closed once a stop that cancels the work is asked for.
func (s *Shutdown) Cancelled() <-chan struct{} { return s.cancel }

// Work is the work the server started, which outlives the request that
// started it and which a stop waits for, or cancels.
type Work struct {
	ctx     context.Context
	cancel  context.CancelFunc
	mu      sync.Mutex
	running int
	closed  bool
	idle    chan struct{}
}

func newWork() *Work {
	ctx, cancel := context.WithCancel(context.Background())
	return &Work{ctx: ctx, cancel: cancel, idle: make(chan struct{})}
}

// Go runs f as the server's work, unless the work is closed; its context
// ends when the work is cancelled.
func (w *Work) Go(f func(ctx context.Context)) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return false
	}
	w.running++
	go func() {
		defer w.done()
		f(w.ctx)
	}()
	return true
}

func (w *Work) done() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.running--
	w.settle()
}

// settle closes idle once nothing more is awaited; the caller holds mu.
func (w *Work) settle() {
	if w.closed && w.running == 0 {
		select {
		case <-w.idle:
		default:
			close(w.idle)
		}
	}
}

// Close lets Wait return once the work running ends.
func (w *Work) Close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = true
	w.settle()
}

// Wait waits for the work, once closed.
func (w *Work) Wait() { <-w.idle }

// Cancel cancels the work.
func (w *Work) Cancel() { w.cancel() }

// Cancelled is closed once the work is cancelled.
func (w *Work) Cancelled() <-chan struct{} { return w.ctx.Done() }

// Auth is the server's credentials.
func (a *API) Auth() *auth.Auth { return a.auth }

// Logger is the Hub logger, including its selected workspace's diagnostics.
func (a *API) Logger() *slog.Logger { return a.log }
