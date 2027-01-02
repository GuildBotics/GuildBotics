// Package hubcli implements the commands only the Hub build has, and hands every
// other command line to cli.
package hubcli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/cli"
	"guildbotics/go/internal/client"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/host"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/runner/ci"
	runnerhost "guildbotics/go/internal/runner/host"
	"guildbotics/go/internal/server"
	"guildbotics/go/internal/server/branvilvault"
	"guildbotics/go/internal/server/ops/auth"
	"guildbotics/go/internal/server/ops/commands"
	opsenvironment "guildbotics/go/internal/server/ops/environment"
	"guildbotics/go/internal/server/ops/scheduler"
	"guildbotics/go/internal/vm"
	"guildbotics/go/internal/workspace"
)

// Run runs the command line args and returns the exit code.
func Run(args []string, stdout, stderr io.Writer) int {
	return runCLI(args, stdout, stderr, hubKey)
}

type keyProvider func(root, language string) config.Keychain

func runCLI(args []string, stdout, stderr io.Writer, keys keyProvider) int {
	if len(args) == 1 && args[0] == "__runner-executor" {
		return runnerExecutor(stdout, stderr)
	}
	var options hubArguments
	command, code := cli.Parse(&options, args, stdout, stderr, true)
	if command == "" {
		return code
	}
	ctx := context.Background()
	entry := cliEntry{keys: keys, stdin: os.Stdin, stdout: stdout, stderr: stderr, language: Language(os.LookupEnv)}
	var err error
	category, action, _ := strings.Cut(command, " ")
	switch category {
	case "machine":
		err = entry.machine(ctx, action, options.Machine)
	case "server":
		return entry.server(ctx, action, options.Server)
	case "workspace":
		err = entry.workspace(ctx, action, options.Workspace)
	case "secrets":
		err = entry.secrets(ctx, action, options.Secrets)
	case "diagnostics":
		if os.Getenv("GUILDBOTICS_RESOLVED_GUEST") != "" {
			return cli.RunShared(args, &options.Commands, command, entry.stdin, stdout, stderr, false)
		}
		err = entry.diagnostics(ctx, action, options.Diagnostics)
	case "service":
		err = entry.service(ctx, action, options.Service)
	case "runner":
		if code, handled := entry.localRunner(ctx, command, options.Runner); handled {
			return code
		}
		return cli.RunShared(args, &options.Commands, command, entry.stdin, stdout, stderr, false)
	case "environment":
		if login := options.Environment.Login; action == "login" && login.Local {
			return cli.LocalLogin(*login, openClaudeOnHub, entry.language, entry.stdin, stdout, stderr)
		}
		err = entry.environment(ctx, action, options.Environment)
	default:
		return cli.RunShared(args, &options.Commands, command, entry.stdin, stdout, stderr, false)
	}
	return entry.outcome(err)
}

type cliEntry struct {
	keys           keyProvider
	stdin          io.Reader
	stdout, stderr io.Writer
	language       string
}

func (e cliEntry) outcome(err error) int {
	if err != nil {
		if localized, ok := errors.AsType[*vm.Failure](err); ok {
			err = errors.New(localized.Text(e.language))
		}
		fmt.Fprintln(e.stderr, "Error: "+environment.Spoken(ci.RunnerError(err, e.language), e.language))
		return 1
	}
	return 0
}

// Language is the language the process's environment names: the first of
// the gettext variables that names one.
func Language(env base.LookupEnv) string {
	if tag, ok := environment.PosixTag(env); ok {
		return base.Language(tag)
	}
	return base.Language(base.UILanguage(context.Background(), env))
}

// serverStart runs the server until a signal stops it: the first SIGINT
// once its work ends, and SIGTERM, which a service manager sends, or a
// second SIGINT cancelling that work.
func (e cliEntry) serverStart(services bool) int {
	language, stderr := e.language, e.stderr
	signals := make(chan os.Signal, 2)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	ready := make(chan *server.Server)
	shutdownReady := make(chan struct{})
	listenerDone := make(chan struct{})
	go func() {
		defer close(listenerDone)
		stopping, cancelling := false, false
		var running *server.Server
		started := ready
		for {
			select {
			case s := <-started:
				running = s
				started = nil
				if stopping {
					running.Stop(cancelling)
				}
				close(shutdownReady)
			case received, ok := <-signals:
				if !ok {
					return
				}
				cancel := received == syscall.SIGTERM || stopping
				if cancel && !cancelling {
					fmt.Fprintln(stderr, base.T(language, "runtime.service_lock.cancelling"))
				} else if !cancel {
					fmt.Fprintln(stderr, base.T(language, "runtime.service_lock.stopping_after_work"))
				}
				stopping, cancelling = true, cancel || cancelling
				if running != nil {
					running.Stop(cancel)
				}
			}
		}
	}()
	stopListening := sync.OnceFunc(func() {
		signal.Stop(signals)
		close(signals)
		<-listenerDone
	})
	defer stopListening()
	opts, err := ServerOptions(language)
	opts.StartServices = services
	var s *server.Server
	if err == nil {
		s, err = server.Start(opts)
	}
	if err != nil {
		stopListening()
		return e.outcome(err)
	}
	ready <- s
	<-shutdownReady
	previousLog := slog.Default()
	slog.SetDefault(s.Logger())
	defer slog.SetDefault(previousLog)
	held, err := s.Serve()
	defer held.Release()
	if err != nil {
		stopListening()
		return e.outcome(err)
	}
	return 0
}

// ServerOptions are the server's options as the process's environment
// names them, with the sentences in language and the machine keychain.
func ServerOptions(language string) (server.Options, error) {
	port, err := protocol.ParsePort(os.Getenv(protocol.PortEnv), language)
	if err != nil {
		return server.Options{}, err
	}
	data, err := base.DataDir(os.LookupEnv)
	if err != nil {
		return server.Options{}, err
	}
	identity, err := base.IdentityRoot(os.LookupEnv)
	if err != nil {
		return server.Options{}, err
	}
	// A build from the repository serves its screens' build.
	ui := ""
	if root := base.SourceRoot(); root != "" {
		ui = filepath.Join(root, "desktop", "dist")
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug - 4}))
	runtime := &microVMs{home: filepath.Join(data, "msb")}
	home := base.UserHome(os.LookupEnv)
	codeHostDir, err := codeHostDirectory(os.LookupEnv, data)
	if err != nil {
		return server.Options{}, err
	}
	gitPath, err := exec.LookPath("git")
	if err != nil {
		return server.Options{}, err
	}
	program, err := os.Executable()
	if err != nil {
		return server.Options{}, err
	}
	hubRunner := &branvil.HubRunner{
		MemberDisk: func() *ci.Disk { return runnerhost.SampleDisk(runtime.home) },
		Program:    program, Env: os.Environ(), DataDir: filepath.Join(filepath.Dir(data), "runner"),
		Execute: func(ctx context.Context, op branvil.RunnerOperation) (branvil.RunnerResult, error) {
			if err := client.ProtectRunnerStorage(filepath.Dir(op.Home), filepath.Dir(data), language, "msb-home"); err != nil {
				return branvil.RunnerResult{}, err
			}
			return executeRunner(ctx, program, op)
		},
	}
	codeHost := server.Branvil(codeHostDir, gitPath, branvilvault.New(identity, filepath.Dir(data), hubKey(filepath.Dir(data), language)), hubRunner, nil)
	chatAttemptLimit := 0
	if value, ok := os.LookupEnv("GUILDBOTICS_CHAT_MAX_ATTEMPTS"); ok {
		chatAttemptLimit = scheduler.AttemptLimit(value)
	}
	return server.Options{
		SSH: hubSSH(),
		Backup: func(ctx context.Context, to string, light bool) error {
			return (cliEntry{language: language}).backup(ctx, data, to, light, !light)
		},
		BuildClient:      func(ctx context.Context, system string) error { return runHubClients(ctx, program, system) },
		ChatAttemptLimit: chatAttemptLimit,
		Data:             data, IdentityRoot: identity, Port: port, Language: language,
		Keychain:      hubKey(filepath.Dir(data), language),
		WorkspaceRoot: os.Getenv(workspace.RootEnv), ConfigDir: os.Getenv(workspace.ConfigDirEnv),
		MachineName:  workspace.MachineName(os.LookupEnv),
		AttemptLimit: scheduler.AttemptLimit(os.Getenv("GUILDBOTICS_TICKET_MAX_ATTEMPTS")),
		UI:           ui, Announce: server.AnnounceOnStdout, CodeHost: codeHost,
		Commands: runtime.runs(logger, &commands.Runner{
			Package: base.PythonPackage(), Home: home, HostLocale: hostLocale,
			HoldAwake: awakeHook(data, logger),
			Inherited: captureEnvironment(os.Environ()), Resolvers: deviceResolvers, LocalAppData: os.Getenv("LOCALAPPDATA"),
		}),
		Environment: &opsenvironment.Service{
			Data: data, IdentityRoot: identity, Home: home, Package: base.PythonPackage(),
			Runtime: runtime.open, Resolvers: deviceResolvers, Log: logger,
		},
		Logger:        logger,
		DiagnosticLog: os.Getenv("GUILDBOTICS_LOG"),
		MemberLocalTime: func() *time.Location {
			name := environment.TimeZone(os.LookupEnv, environment.OSTimeZone)
			if location, err := time.LoadLocation(name); err == nil {
				return location
			}
			return time.UTC
		},
	}, nil
}

// microVMs is the microVM runtime under home, opened when first needed,
// and again when next needed while it cannot be opened: a server on a
// machine without the runtime serves everything else, and its preflight
// says why no command starts here.
type microVMs struct {
	home   string
	mu     sync.Mutex
	opened *vm.Runtime
}

func (m *microVMs) open(ctx context.Context) (*vm.Runtime, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.opened == nil {
		runtime, err := vm.OpenBuilder(ctx, m.home, host.RuntimeFiles(), os.LookupEnv)
		if err != nil {
			return nil, err
		}
		m.opened = runtime
	}
	return m.opened, nil
}

// runs gives runner's runs the runtime, which the runner drains.
func (m *microVMs) runs(log *slog.Logger, runner *commands.Runner) *commands.Runner {
	runner.Guest = func(ctx context.Context) (environment.Guest, error) {
		runtime, err := m.open(ctx)
		if err != nil {
			return environment.MicroVM{Unavailable: err}, nil
		}
		return environment.MicroVM{Runtime: environment.LocalRuntime{Runtime: runtime}, Log: log}, nil
	}
	runner.Drain = func(ctx context.Context) {
		// The screens read the runtime while it drains.
		m.mu.Lock()
		opened := m.opened
		m.mu.Unlock()
		if opened != nil {
			opened.Drain(ctx)
		}
	}
	return runner
}

// hostLocale is the host's UI language as gettext names it ("" when the
// operating system names none) and its IANA time zone, read afresh for each
// command's guest.
func hostLocale(ctx context.Context) (string, string) {
	return environment.UILanguage(ctx, os.LookupEnv), environment.TimeZone(os.LookupEnv, environment.OSTimeZone)
}

// deviceResolvers are the device's IPv4 nameservers; on Windows,
// powershell lists them.
func deviceResolvers() []string {
	powershell := ""
	if runtime.GOOS == "windows" {
		path, err := exec.LookPath("powershell.exe")
		if err != nil {
			return nil
		}
		powershell = path
	}
	return environment.DeviceResolvers(context.Background(), powershell)
}

// captureEnvironment gives runs a stable host view while the guest's own
// environment is constructed independently from its access policy.
func captureEnvironment(values []string) base.LookupEnv {
	env := make(map[string]string, len(values))
	for _, value := range values {
		if name, value, ok := strings.Cut(value, "="); ok {
			env[name] = value
		}
	}
	return func(name string) (string, bool) { value, ok := env[name]; return value, ok }
}

func awakeHook(data string, logger *slog.Logger) func() func() {
	if runtime.GOOS != "darwin" {
		return nil
	}
	warn := sync.OnceFunc(func() {
		logger.Warn(base.T("en", "app_api.errors.keep_awake_unavailable"))
	})
	return func() func() {
		cmd := base.Command(context.Background(), "/usr/bin/caffeinate", []string{"-i"}, []string{}, data)
		if err := cmd.Start(); err != nil {
			warn()
			return func() {}
		}
		done := make(chan struct{})
		go func() {
			_ = cmd.Wait()
			close(done)
		}()
		return func() {
			_ = cmd.Process.Kill()
			<-done
		}
	}
}

func hubSSH() auth.SSH {
	if runtime.GOOS == "windows" {
		return auth.SSH{ProgramData: os.Getenv("ProgramData"), Instance: os.Getenv("GUILDBOTICS_HUB_INSTANCE")}
	}
	return auth.SSH{}
}
