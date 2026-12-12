package client

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"guildbotics"
	"guildbotics/go/internal/base"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/runner"
	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/runner/executor"
	"guildbotics/go/internal/vm"
	"guildbotics/go/internal/workspace"
)

// Remote runner enrollment and per-user services.

// The platforms a runner joins on: Windows x86_64 and Linux x86_64.
const (
	windowsJoin = runtime.GOOS == "windows" && runtime.GOARCH == "amd64"
	linuxJoin   = runtime.GOOS == "linux" && runtime.GOARCH == "amd64"
)

// runnerService is the keychain service on Windows, and the credential's
// name in the systemd unit and in $CREDENTIALS_DIRECTORY on Linux.
const runnerService = "guildbotics-runner"

// childVariables are the variables the service managers' tools get from
// this process: what reaches the user's systemd and D-Bus, and what
// Windows PowerShell needs to load its modules.
var childVariables = []string{
	"PATH", "HOME", "USER", "LOGNAME", "XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS",
	"SystemRoot", "SystemDrive", "windir", "PATHEXT", "ComSpec", "USERPROFILE", "USERNAME", "USERDOMAIN",
	"COMPUTERNAME", "TEMP", "TMP", "APPDATA", "LOCALAPPDATA", "ProgramData", "ProgramFiles",
	"ProgramFiles(x86)", "PSModulePath",
}

func childEnv(lookup base.LookupEnv) []string {
	env := []string{}
	for _, name := range childVariables {
		if value, ok := lookup(name); ok {
			env = append(env, name+"="+value)
		}
	}
	return env
}

// ParseRunnerArgs reads `guildbotics runner`'s arguments: the flags
// (--work-dir, --url, --token, --config, --data-dir, with the variables
// GUILDBOTICS_RUNNER_URL, GUILDBOTICS_RUNNER_TOKEN and
// GUILDBOTICS_CODE_HOST_DATA_DIR when not given) or one subcommand (join,
// register <name>, pull <image>, doctor). An empty variable is not given.
func ParseRunnerArgs(args []string, lookup base.LookupEnv) (runner.Options, error) {
	var o runner.Options
	flags := map[string]*string{
		"--work-dir": &o.WorkDir, "--url": &o.URL, "--token": &o.Token, "--config": &o.Config, "--data-dir": &o.DataDir,
	}
	flagged := false
	for len(args) > 0 && strings.HasPrefix(args[0], "--") {
		name, value, inline := strings.Cut(args[0], "=")
		target, known := flags[name]
		switch {
		case !known:
			return o, fmt.Errorf("unexpected argument '%s' found", name)
		case *target != "":
			return o, fmt.Errorf("the argument '%s <%s>' cannot be used multiple times", name, strings.ToUpper(name[2:]))
		case !inline && len(args) < 2:
			return o, fmt.Errorf("a value is required for '%s <%s>' but none was supplied", name, strings.ToUpper(name[2:]))
		case !inline:
			value, args = args[1], args[1:]
		}
		*target, args, flagged = value, args[1:], true
	}
	command := runner.Command{Kind: runner.Serve}
	if len(args) > 0 {
		switch {
		case flagged:
			return o, fmt.Errorf("the subcommand '%s' cannot be used with the runner's flags", args[0])
		case len(args) == 1 && args[0] == "join":
			command.Kind = runner.Join
		case len(args) == 1 && args[0] == "doctor":
			command.Kind = runner.Doctor
		case len(args) == 2 && args[0] == "register":
			command = runner.Command{Kind: runner.Register, Name: args[1]}
		case len(args) == 2 && args[0] == "pull":
			command = runner.Command{Kind: runner.Pull, Image: args[1]}
		default:
			return o, fmt.Errorf("unrecognized subcommand '%s'", strings.Join(args, " "))
		}
	}
	o.Command = command
	for name, target := range map[string]*string{
		"GUILDBOTICS_RUNNER_URL": &o.URL, "GUILDBOTICS_RUNNER_TOKEN": &o.Token, "GUILDBOTICS_CODE_HOST_DATA_DIR": &o.DataDir,
	} {
		if value, _ := lookup(name); *target == "" {
			*target = value
		}
	}
	return o, nil
}

// JoinRunner joins this machine as the Hub's runner through the owner's
// consent, and registers the per-user service that serves it.
func JoinRunner(ctx context.Context, m Machine) error {
	return join(ctx, m, windowsJoin, linuxJoin)
}

func join(ctx context.Context, m Machine, windows, linux bool) error {
	language := language(ctx, m.Env.Lookup)
	systemd, err := joinPlatform(windows, linux, language, func() error {
		kvm, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0)
		if err == nil {
			kvm.Close()
		}
		return err
	})
	if err != nil {
		return err
	}
	port, err := protocol.ParsePort(m.Env.get(protocol.PortEnv), language)
	if err != nil {
		return err
	}
	data, err := base.DataDir(m.Env.Lookup)
	if err != nil {
		return err
	}
	// Prove the forwarded Hub is reachable before opening the consent screen.
	if _, _, err := cliServer(ctx, data, language, m.Env); err != nil {
		return err
	}
	device, err := workspace.EnsureDeviceIdentity(data, workspace.MachineName(m.Env.Lookup), time.Now())
	if err != nil {
		return err
	}
	machineRoot, err := machineRoot(m.Env)
	if err != nil {
		return err
	}
	// The credential and task are per OS user and port, even when a
	// development machine root differs; replacements coordinate there too.
	home := base.UserHome(m.Env.Lookup)
	if home == "" {
		return serviceError(language)
	}
	scope := filepath.Join(home, ".guildbotics", "runner")
	lock, err := base.HoldLock(filepath.Join(scope, "join-"+strconv.Itoa(port)+".lock"), base.SharedWriteTimeout)
	if err != nil {
		return err
	}
	defer lock.Release()
	// systemd ignores a credential path that is not absolute and normalized.
	canonical, err := base.Canonicalize(scope)
	if err != nil {
		return err
	}
	credential := filepath.Join(canonical, runnerService+"-"+strconv.Itoa(port)+".cred")
	env := childEnv(m.Env.Lookup)
	var unit string
	if systemd {
		var ok bool
		if unit, ok = serviceUnit(m.Executable, port, machineRoot, credential); !ok {
			return serviceError(language)
		}
		if err := systemctl(ctx, m, language, "show", "--property=Version"); err != nil {
			return err
		}
		// Before consent: a token that could not be kept would be issued in vain.
		if _, err := encrypt(ctx, m.LookPath, []byte("probe"), language, env); err != nil {
			return err
		}
		// Without lingering, the user's service manager starts only at a login.
		if err := linger(ctx, m, language); err != nil {
			return err
		}
	}
	if _, err := prepareRuntime(ctx, filepath.Join(machineRoot, "runner", "runtime"), language, m.Transport); err != nil {
		return err
	}
	token, err := connectRunner(ctx, port, strings.ReplaceAll(device.DeviceID, "-", ""), language, m.Stdout, m.Open)
	if err != nil {
		return err
	}
	if systemd {
		encrypted, err := encrypt(ctx, m.LookPath, []byte(token), language, env)
		if err == nil {
			err = base.AtomicWriteMode(credential, encrypted, 0o600)
		}
		if err == nil {
			err = installSystemd(ctx, m, port, unit, language)
		}
		if err != nil {
			return err
		}
	} else {
		if err := m.Keychain(runnerService, account(port)).Set(token); err != nil {
			return err
		}
		shell, err := m.LookPath("powershell.exe")
		if err != nil {
			return serviceError(language)
		}
		script := encodeCommand(serviceScript(m.Executable, port, machineRoot))
		cmd := base.Command(ctx, shell, []string{"-NoProfile", "-NonInteractive", "-EncodedCommand", script}, env, filepath.Dir(shell))
		cmd.Stdout, cmd.Stderr = m.Stdout, m.Stderr
		if cmd.Run() != nil {
			return serviceError(language)
		}
	}
	_, err = fmt.Fprintln(m.Stdout, base.T(language, "cli.server.runner_joined"))
	return err
}

// machineRoot is the machine root, absolute.
func machineRoot(env Environment) (string, error) {
	root, err := base.MachineRoot(env.Lookup)
	if err != nil || filepath.IsAbs(root) {
		return root, err
	}
	if env.Cwd == "" {
		return "", errors.New("current directory is unavailable")
	}
	return filepath.Join(env.Cwd, root), nil
}

// joinPlatform is whether the runner joins as a systemd service (Linux,
// where kvm opens /dev/kvm for reading and writing) rather than a scheduled
// task (Windows), refusing other platforms.
func joinPlatform(windows, linux bool, language string, kvm func() error) (bool, error) {
	if linux {
		if err := kvm(); err != nil {
			return false, errors.New(base.T(language, "cli.server.runner_kvm_unavailable", "reason", err.Error()))
		}
	}
	if !windows && !linux {
		return false, errors.New(base.T(language, "cli.server.runner_join_unsupported"))
	}
	return linux, nil
}

func serviceError(language string) error {
	return errors.New(base.T(language, "cli.server.runner_service_failed"))
}

// encrypt encrypts secret for this user's service manager with systemd's
// default key (TPM2 and the host key), which needs no login to decrypt at
// boot.
func encrypt(ctx context.Context, lookPath func(string) (string, error), secret []byte, language string, env []string) ([]byte, error) {
	failed := func(reason string) error {
		return errors.New(base.T(language, "cli.server.runner_credential_unavailable", "reason", reason))
	}
	program, err := lookPath("systemd-creds")
	if err != nil {
		return nil, failed(err.Error())
	}
	var stdout, stderr bytes.Buffer
	cmd := base.Command(ctx, program, []string{"--user", "encrypt", "--name=" + runnerService, "-", "-"}, env, "/")
	// A refusal may exit before reading; its status and stderr tell why.
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(secret), &stdout, &stderr
	err = cmd.Run()
	if _, exited := errors.AsType[interface {
		error
		ExitCode() int
	}](err); err != nil && !exited {
		return nil, failed(err.Error())
	}
	if err != nil || stdout.Len() == 0 {
		return nil, failed(strings.TrimSpace(base.UTF8Lossy(stderr.Bytes())))
	}
	return stdout.Bytes(), nil
}

func linger(ctx context.Context, m Machine, language string) error {
	failed := errors.New(base.T(language, "cli.server.runner_linger_failed"))
	program, err := m.LookPath("loginctl")
	if err != nil {
		return failed
	}
	cmd := base.Command(ctx, program, []string{"enable-linger"}, childEnv(m.Env.Lookup), "/")
	cmd.Stderr = m.Stderr
	if cmd.Run() != nil {
		return failed
	}
	return nil
}

func systemctl(ctx context.Context, m Machine, language string, args ...string) error {
	program, err := m.LookPath("systemctl")
	if err != nil {
		return serviceError(language)
	}
	cmd := base.Command(ctx, program, append([]string{"--user"}, args...), childEnv(m.Env.Lookup), "/")
	cmd.Stderr = m.Stderr
	if cmd.Run() != nil {
		return serviceError(language)
	}
	return nil
}

// installSystemd writes the unit to the user's systemd configuration and
// (re)starts it.
func installSystemd(ctx context.Context, m Machine, port int, unit, language string) error {
	dir := m.Env.get("XDG_CONFIG_HOME")
	if !filepath.IsAbs(dir) {
		if dir = base.UserHome(m.Env.Lookup); dir == "" {
			return serviceError(language)
		}
		dir = filepath.Join(dir, ".config")
	}
	name := runnerService + "-" + strconv.Itoa(port) + ".service"
	if err := base.AtomicWrite(filepath.Join(dir, "systemd", "user", name), []byte(unit)); err != nil {
		return err
	}
	for _, args := range [][]string{{"daemon-reload"}, {"enable", name}, {"restart", name}} {
		if err := systemctl(ctx, m, language, args...); err != nil {
			return err
		}
	}
	return nil
}

// serviceUnit is the systemd unit of the runner, carrying only the
// connection's coordinates and where the encrypted token is. systemd
// expands specifiers in every directive and dollar references only in
// ExecStart; a credential path is taken unquoted. False when a path has a
// control character or is not UTF-8.
func serviceUnit(executable string, port int, machineRoot, credential string) (string, bool) {
	plain := func(path string) bool {
		return utf8.ValidString(path) && !strings.ContainsFunc(path, unicode.IsControl)
	}
	quoted := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%")
	if !plain(executable) || !plain(machineRoot) || !plain(credential) {
		return "", false
	}
	return fmt.Sprintf(`[Unit]
Description=GuildBotics CI runner (port %[1]d)
After=hub-forward.service
StartLimitIntervalSec=0

[Service]
Type=exec
Environment="GUILDBOTICS_SERVER_PORT=%[1]d"
Environment="GUILDBOTICS_HOME=%[2]s"
UnsetEnvironment=GUILDBOTICS_RUNNER_TOKEN
LoadCredentialEncrypted=%[3]s:%[4]s
ExecStart=/usr/bin/env -- "%[5]s" runner
Restart=always
RestartSec=15

[Install]
WantedBy=default.target
`, port, quoted.Replace(machineRoot), runnerService, strings.ReplaceAll(credential, "%", "%%"),
		strings.ReplaceAll(quoted.Replace(executable), "$", "$$")), true
}

// ServeRunner runs `guildbotics runner` other than join against the
// forwarded Hub, with this machine's runtime and member-run worker.
// Returns the exit code.
func ServeRunner(ctx context.Context, o runner.Options, m Machine) (int, error) {
	language := language(ctx, m.Env.Lookup)
	port, err := protocol.ParsePort(m.Env.get(protocol.PortEnv), language)
	if err != nil {
		return 1, err
	}
	needsRuntime := o.Command.NeedsRuntime()
	// Credentials come before downloading a runtime or creating runner state.
	if err := resolveToken(&o, language, func() (string, bool, error) { return storedToken(m, port) }); err != nil {
		return 1, err
	}
	machineRoot, err := machineRoot(m.Env)
	if err != nil {
		return 1, err
	}
	root := filepath.Join(machineRoot, "runner")
	o.DefaultWorkDir, o.RunnerHome, o.Dir, o.Git, o.Transport = filepath.Join(root, "work"), root, m.Env.Cwd, m.Env.Git, m.Transport
	o.Stdout, o.Stderr = m.Stdout, m.Stderr
	joinable := windowsJoin || linuxJoin
	code, err := runner.Configured(ctx, o, "http://127.0.0.1:"+strconv.Itoa(port), root,
		func(context.Context) (string, error) {
			return "", errors.New(base.T(language, "cli.server.runner_join_required"))
		},
		func(ctx context.Context, s *runner.Settings) error {
			var opened *vm.Runtime
			if needsRuntime && joinable {
				files, err := prepareRuntime(ctx, filepath.Join(root, "runtime"), language, m.Transport)
				if err != nil {
					return err
				}
				if opened, err = vm.Open(ctx, s.MsbHome, files); err != nil {
					if failure, ok := errors.AsType[*vm.Failure](err); ok {
						return errors.New(failure.Text(language))
					}
					return err
				}
				s.RuntimeFiles = files
			}
			s.MemberSnapshots = environment.SnapshotsDir(s.MsbHome)
			if joinable {
				s.MemberRuns = memberWorker(filepath.Join(root, "member-runs"), s.MsbHome, opened, s.Transport, s.Log)
			}
			return nil
		})
	if errors.Is(err, runner.ErrVersionChanged) {
		err = errors.New(base.T(language, "cli.server.runner_version_changed"))
	}
	return code, err
}

// memberWorker is the runner's member-run worker over its work directory
// and the runtime home CI uses, on runtime as the runner opened it (nil
// when the command opened none).
func memberWorker(work, msbHome string, runtime *vm.Runtime, transport http.RoundTripper, log *slog.Logger) runner.MemberRuns {
	o := WorkerOptions{Root: work, VMHome: msbHome, Transport: transport, Log: log}
	if runtime != nil {
		o.Runtime = runtime
	} else {
		o.Unavailable = errors.New("the microVM runtime is not open")
	}
	o.Guest = environment.MicroVM{Runtime: runtime, Unavailable: o.Unavailable, Log: log}
	o.Images = executor.NewMicrosandbox(executor.Options{Home: msbHome, Runtime: runtime, RuntimeError: o.Unavailable,
		Runner: "member-runs", Log: log})
	return NewWorker(o)
}

// RunnerUpdateServer is the server a serving runner checks for an update
// at: the one it claims from, refused before any request as claiming would
// refuse it. Token is the token it claims with.
func RunnerUpdateServer(ctx context.Context, o runner.Options, m Machine) (server string, token func() (string, error), err error) {
	language := language(ctx, m.Env.Lookup)
	port, err := protocol.ParsePort(m.Env.get(protocol.PortEnv), language)
	if err != nil {
		return "", nil, err
	}
	server, err = runnerServer(o.URL, port)
	return server, func() (string, error) {
		if o.Token != "" {
			return o.Token, nil
		}
		token, found, err := storedToken(m, port)
		if err == nil && !found {
			err = errors.New(base.T(language, "cli.server.runner_join_required"))
		}
		return token, err
	}, err
}

func runnerServer(url string, port int) (string, error) {
	if url == "" {
		url = "http://127.0.0.1:" + strconv.Itoa(port)
	}
	return ci.NormalizeBaseURL(url)
}

// resolveToken gives o the stored token when it serves without one.
func resolveToken(o *runner.Options, language string, stored func() (string, bool, error)) error {
	if !o.NeedsToken() {
		return nil
	}
	token, found, err := stored()
	if err != nil {
		return err
	}
	if !found {
		return errors.New(base.T(language, "cli.server.runner_join_required"))
	}
	o.Token = token
	return nil
}

// storedToken is the joined runner's token. The Linux service reads the
// one systemd decrypted for it, never the keyring, which stays locked until
// someone logs in to the desktop.
func storedToken(m Machine, port int) (string, bool, error) {
	credentials, _ := m.Env.Lookup("CREDENTIALS_DIRECTORY")
	return stored(linuxJoin, credentials, m.Keychain(runnerService, account(port)).Read)
}

func stored(systemd bool, credentials string, keychain func() (string, bool, error)) (string, bool, error) {
	if !systemd {
		return keychain()
	}
	if credentials == "" {
		return "", false, nil
	}
	token, found, err := base.ReadIfPresent(filepath.Join(credentials, runnerService))
	return strings.TrimSpace(string(token)), found, err
}

// literal is text as a PowerShell single-quoted string.
func literal(text string) string { return "'" + strings.ReplaceAll(text, "'", "''") + "'" }

// encodeCommand is script as powershell -EncodedCommand takes it: base64
// of UTF-16LE.
func encodeCommand(script string) string {
	var data []byte
	for _, unit := range utf16.Encode([]rune(script)) {
		data = binary.LittleEndian.AppendUint16(data, unit)
	}
	return base64.StdEncoding.EncodeToString(data)
}

// serviceScript registers the runner's scheduled task, which supervises
// the runner. No credentials enter the task or the child's command line.
func serviceScript(executable string, port int, machineRoot string) string {
	read := func(name string) string {
		data, err := guildbotics.Assets.ReadFile("crates/gb-server/src/client/" + name)
		if err != nil {
			panic(err) // embedded
		}
		return string(data)
	}
	supervisor := fmt.Sprintf("$env:GUILDBOTICS_SERVER_PORT='%d'; $env:GUILDBOTICS_HOME=%s;\n$runner=%s\n%s",
		port, literal(machineRoot), literal(executable), read("runner-loop.ps1"))
	return strings.NewReplacer("$port = 0", "$port = "+strconv.Itoa(port),
		"$encoded = ''", "$encoded = '"+encodeCommand(supervisor)+"'").Replace(read("runner-service.ps1"))
}
