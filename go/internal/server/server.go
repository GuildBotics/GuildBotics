package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/ops/auth"
	"guildbotics/go/internal/server/ops/commands"
	"guildbotics/go/internal/server/ops/environment"
	"guildbotics/go/internal/server/ops/execution"
	"guildbotics/go/internal/server/ops/membergit"
	"guildbotics/go/internal/server/ops/memberruns"
	"guildbotics/go/internal/workspace"
)

// embeddedCloseTimeout bounds the wait for the connections a code host
// keeps open (its event streams, a Git client) once it is closing.
const embeddedCloseTimeout = 5 * time.Second

// Options are what a server starts from, as its entry reads them.
type Options struct {
	SSH    auth.SSH
	Backup func(context.Context, string, bool) error
	// BuildClient builds and publishes this build's client for a system.
	BuildClient   func(ctx context.Context, system string) error
	DiagnosticLog string
	// StartServices starts the service even if its workspace disables auto-start.
	StartServices bool
	// Data is the machine's own records: <machine root>/data.
	Data string
	// IdentityRoot is the root of the members' identities.
	IdentityRoot string
	// Port is the loopback port the server listens on.
	Port int
	// Tests keep the assigned port bound from setup through Serve.
	listener net.Listener
	// Language is the sentences' language on the console.
	Language string
	// WorkspaceRoot and ConfigDir name the workspace to open, if any;
	// otherwise the one last selected on this machine opens.
	WorkspaceRoot, ConfigDir string
	// MachineName names this machine's identity when it is created.
	MachineName string
	// UI is the build of the screens (desktop/dist), or "".
	UI string
	// Keychain holds the machine's key to its secret stores.
	Keychain config.Keychain
	// Announce tells the launcher the server listens on the port, once
	// the owner token is kept. AnnounceOnStdout tells the launcher that
	// started the process.
	Announce func(port int) error
	// CodeHost embeds a code host on the listener.
	CodeHost *CodeHost
	// Commands runs the commands the API is asked to run.
	Commands *commands.Runner
	// Environment is the device's agent environment, which the API's
	// environment routes read and whose selected workspace's snapshot the
	// server keeps built; without one, nothing is kept built.
	Environment      *environment.Service
	Logger           *slog.Logger
	Now              func() time.Time
	MemberLocalTime  func() *time.Location
	AttemptLimit     int
	ChatAttemptLimit int
}

// CodeHost is a code host the server embeds on its listener.
type CodeHost struct {
	// HookPaths are called by the code host's Git hooks with their own
	// secret, so they skip the Host and Origin checks.
	HookPaths []string
	// Prepare readies the code host, given the server's credentials, its
	// machine records data, its member-run queue and the selected workspace's
	// active agents; its routes answer 503 meanwhile, and no switch of the
	// workspace happens.
	Prepare func(ctx context.Context, credentials *auth.Auth, data string, runs *MemberRuns, roster Roster) (Embedded, error)
}

// Embedded is a code host ready on the listener. One that runs CI also
// offers api.CIImages, which the owner's CI image routes act through.
type Embedded interface {
	http.Handler
	// Drain waits for the CI jobs it gave out, until ctx ends.
	Drain(ctx context.Context) error
	// CloseEvents ends its event streams, so the listener can close.
	CloseEvents()
	// Close closes what it holds, once the listener is closed.
	Close()
}

// Server holds the machine's lock and listens on its port.
type Server struct {
	opts        Options
	lock        *base.FileLock
	listener    net.Listener
	api         *api.API
	credentials *auth.Auth
	runs        *MemberRuns
}

// Held is the machine's lock, which the process keeps until everything it
// runs has stopped: whoever stops the server waits for it.
type Held struct{ lock *base.FileLock }

// Release releases the lock, the last thing the server does.
func (h *Held) Release() { h.lock.Release() }

// Start holds the machine's lock before binding or touching any records,
// binds the loopback port, keeps the owner token, and says that it listens.
func Start(opts Options) (*Server, error) {
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	for _, root := range []string{filepath.Dir(opts.Data), opts.IdentityRoot} {
		if err := base.PrivateDirectory(root); err != nil {
			return nil, err
		}
	}
	lock, err := protocol.HoldLock(opts.Data, opts.Port, opts.Language)
	if err != nil {
		return nil, err
	}
	s, err := start(opts, lock)
	if err != nil {
		lock.Release()
		return nil, err
	}
	return s, nil
}

func start(opts Options, lock *base.FileLock) (*Server, error) {
	// Only the process that holds the port touches the credentials of the
	// server on it, so a failed bind leaves a running server's sessions
	// alone.
	listener := opts.listener
	if listener == nil {
		var err error
		listener, err = net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(opts.Port)))
		if err != nil {
			return nil, err
		}
	}
	credentials, err := auth.Open(opts.Data, opts.Port, opts.Now)
	if unreadable, ok := errors.AsType[*auth.UnreadableRecordsError](err); ok {
		err = errors.New(unreadable.Sentence(opts.Language))
	}
	var runs *MemberRuns
	if err == nil {
		var hub *memberruns.Hub
		hub, err = memberruns.Open(filepath.Join(opts.Data, memberruns.PlacementsFile), opts.Logger)
		runs = &MemberRuns{Hub: hub, Machine: memberruns.Machine{Data: opts.Data, IdentityRoot: opts.IdentityRoot}}
		if opts.Commands != nil {
			runs.Machine.Package = opts.Commands.Package
		}
	}
	// Before the notice: the launcher reads the owner token once told.
	if err == nil && opts.Announce != nil {
		err = opts.Announce(opts.Port)
	}
	if err != nil {
		_ = listener.Close()
		return nil, err
	}
	// A workspace that cannot be opened leaves the server running for the
	// screens to choose another.
	selected, err := workspace.Restore(opts.Data, opts.WorkspaceRoot, opts.ConfigDir)
	if err != nil {
		opts.Logger.Error("cannot open the workspace", "error", err)
	}
	if selected != "" {
		if err := execution.Recover(opts.IdentityRoot, selected); err != nil {
			opts.Logger.Error("cannot recover interrupted runs", "error", err)
		} else if _, err := workspace.EnsureWorkspaceIdentity(opts.IdentityRoot, selected, opts.Now()); err != nil {
			opts.Logger.Error("cannot open workspace identity", "error", err)
		}
	}
	options := api.Options{
		SSH:              opts.SSH,
		Backup:           opts.Backup,
		BuildClient:      opts.BuildClient,
		Auth:             credentials,
		Data:             opts.Data,
		IdentityRoot:     opts.IdentityRoot,
		MachineName:      opts.MachineName,
		UI:               opts.UI,
		InstanceID:       instanceID(),
		Keychain:         opts.Keychain,
		Workspace:        selected,
		Commands:         opts.Commands,
		Environment:      opts.Environment,
		Logger:           opts.Logger,
		DiagnosticLog:    opts.DiagnosticLog,
		Now:              opts.Now,
		MemberLocalTime:  opts.MemberLocalTime,
		AttemptLimit:     opts.AttemptLimit,
		ChatAttemptLimit: opts.ChatAttemptLimit,
		MemberRuns:       runs.Hub,
	}
	if opts.CodeHost != nil {
		options.CodeHost, options.HookPaths = true, opts.CodeHost.HookPaths
	}
	return &Server{opts, lock, listener, api.New(options), credentials, runs}, nil
}

func instanceID() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// Logger is the process logger while the Hub is running.
func (s *Server) Logger() *slog.Logger { return s.api.Logger() }

// BaseURL is the server's own URL.
func (s *Server) BaseURL() string { return "http://" + s.listener.Addr().String() }

// Stop asks the server to stop, waiting for its work or, with force,
// cancelling it, as POST /shutdown does.
func (s *Server) Stop(force bool) { s.api.Shutdown.Request(force) }

// Serve serves until a stop is asked for, then waits for the work it
// started, and hands back the machine's lock with how serving ended. The
// screens and the CLI stay available while the server drains: the API
// refuses only what would start more work for it to wait for.
func (s *Server) Serve() (*Held, error) {
	closeForward, err := s.credentials.ForwardListener(s.opts.Port, s.opts.SSH)
	if err != nil {
		_ = s.listener.Close()
		return &Held{s.lock}, err
	}
	defer closeForward()
	release, err := preventSleep()
	if err != nil {
		_ = s.listener.Close()
		return &Held{s.lock}, err
	}
	defer release()
	shutdown, work := s.api.Shutdown, s.api.Work
	// Every request reaches the API's guard: net/http would answer OPTIONS *
	// itself, without the Host check and the security headers.
	network := &http.Server{
		Handler: s.api.Handler(), DisableGeneralOptionsHandler: true,
		ErrorLog: slog.NewLogLogger(s.api.Logger().Handler(), slog.LevelWarn),
	}
	served := make(chan error, 1)
	s.api.StartSystemSession()
	go func() { served <- network.Serve(s.listener) }()
	startup, abortStartup := s.prepare()
	if startup == nil {
		s.api.StartService(context.Background(), s.opts.StartServices)
	}
	// The selected workspace's snapshot is kept built until a stop is
	// asked for.
	upkeep, stopUpkeep := context.WithCancel(context.Background())
	upkept := new(sync.WaitGroup)
	upkept.Go(func() { s.api.MaintainDiagnostics(upkeep) })
	upkept.Go(func() {
		if s.opts.Environment != nil {
			s.opts.Environment.Upkeep(upkeep, s.api.Admit, func() string { return s.api.Selected().Workspace })
		}
	})
	cancelled := make(chan struct{})
	go func() {
		select {
		case <-shutdown.Cancelled():
			work.Cancel()
			s.api.MemberWork.Cancel()
			s.api.StopService(true, false)
		case <-cancelled:
		}
	}()
	var embedded Embedded
	var failure error
	select {
	case <-shutdown.Stopped():
	case result := <-startup:
		embedded, failure = result.embedded, result.err
		startup = nil
		if failure == nil {
			s.keepMemberRuns(upkeep, embedded, upkept)
			s.api.StartService(context.Background(), s.opts.StartServices)
			select {
			case <-shutdown.Stopped():
			case err := <-served:
				failure = err
			}
		}
	case err := <-served:
		failure = err
	}
	shutdown.Request(false)
	stopUpkeep()
	upkept.Wait()
	if startup != nil {
		// A preparation that finished keeps its code host for the drain.
		abortStartup()
		if result := <-startup; result.err == nil {
			embedded = result.embedded
		}
	}
	s.api.StopService(false, shutdown.Interrupting())
	work.Close()
	work.Wait()
	s.api.FinishSystemSession()
	if s.opts.Commands != nil && s.opts.Commands.Drain != nil {
		s.opts.Commands.Drain(context.Background())
	}
	// CI keeps giving out jobs until GuildBotics' own work finishes; a
	// forced stop, even one asked for meanwhile, skips the wait.
	if embedded != nil {
		draining, drained := context.WithCancel(context.Background())
		go func() {
			select {
			case <-shutdown.Cancelled():
				drained()
			case <-draining.Done():
			}
		}()
		select {
		case <-shutdown.Cancelled():
		default:
			if err := embedded.Drain(draining); err != nil && draining.Err() == nil {
				failure = err
			}
		}
		drained()
	}
	// Running commands and CI can still report results until both have drained.
	s.api.MemberWork.Close()
	s.api.MemberWork.Wait()
	if embedded != nil {
		embedded.CloseEvents()
		closing, closed := context.WithTimeout(context.Background(), embeddedCloseTimeout)
		if network.Shutdown(closing) != nil {
			_ = network.Close()
		}
		closed()
		embedded.Close()
	} else {
		_ = network.Shutdown(context.Background())
	}
	close(cancelled)
	if errors.Is(failure, http.ErrServerClosed) {
		failure = nil
	}
	return &Held{s.lock}, failure
}

// keepMemberRuns, until ctx ends, lets go of the member-run checkouts of
// closed work and of deleted runners, from now on: what the Hub left behind
// while it was down is collected at once.
func (s *Server) keepMemberRuns(ctx context.Context, embedded Embedded, upkept *sync.WaitGroup) {
	provider, ok := embedded.(interface{ MemberApp() *branvil.App })
	if !ok || provider.MemberApp() == nil {
		return
	}
	app := provider.MemberApp()
	var volumes func(context.Context) (membergit.Volumes, error)
	if environment := s.opts.Environment; environment != nil && environment.Runtime != nil {
		volumes = func(ctx context.Context) (membergit.Volumes, error) { return environment.Runtime(ctx) }
	}
	upkept.Go(func() {
		s.runs.Hub.Upkeep(ctx, app, func() string { return s.api.Selected().Workspace }, volumes, s.opts.IdentityRoot)
	})
}

// Roster reads the active agents, name by person ID, each time it is called.
type Roster func() (map[string]string, error)

// activeAgents is the selected workspace's active agents, which the code
// host assigns repairs to: none while no workspace is selected.
func (s *Server) activeAgents() (map[string]string, error) {
	agents := map[string]string{}
	root := s.api.Selected().Workspace
	if root == "" {
		return agents, nil
	}
	team, err := config.LoadTeam(filepath.Join(root, ".guildbotics", "config"), s.opts.IdentityRoot)
	if err != nil {
		return nil, err
	}
	for _, m := range team.Members {
		if m.IsActive && m.PersonType == "agent" {
			agents[m.PersonID] = m.Name
		}
	}
	return agents, nil
}

type prepared struct {
	embedded Embedded
	err      error
}

// prepare readies the embedded code host, if any, holding off every switch
// of the workspace meanwhile; abort cancels a preparation not yet finished.
func (s *Server) prepare() (<-chan prepared, func()) {
	result := make(chan prepared, 1)
	if s.opts.CodeHost == nil {
		return nil, func() {}
	}
	release := s.api.Switch()
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		defer release()
		embedded, err := s.opts.CodeHost.Prepare(ctx, s.credentials, s.opts.Data, s.runs, s.activeAgents)
		if err == nil && ctx.Err() != nil {
			embedded.CloseEvents()
			embedded.Close()
			embedded, err = nil, ctx.Err()
		}
		if err == nil {
			s.api.AttachCodeHost(embedded)
			if problem := s.api.RecoverStorage(); problem != nil {
				s.api.Logger().Error("cannot recover workspace move", "error", problem)
			}
			s.api.Logger().Info("Code host ready on the shared listener")
		}
		result <- prepared{embedded, err}
	}()
	return result, cancel
}
