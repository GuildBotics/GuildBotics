package client

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/runner"
	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/runner/executor"
	"guildbotics/go/internal/runner/native"
	"guildbotics/go/internal/vm"
)

// ProtectRunnerStorage checks the root first, then any existing children
// whose permissions can differ from those on their parent.
func ProtectRunnerStorage(root, machine, language string, children ...string) error {
	if err := protectStorage(root, machine, language); err != nil {
		return err
	}
	for _, child := range children {
		if err := protectStorage(filepath.Join(root, child), machine, language); err != nil {
			return err
		}
	}
	return nil
}

// runnerService is the keychain service on Windows and macOS, and the credential's
// name in the systemd unit and in $CREDENTIALS_DIRECTORY on Linux.
const runnerService = "guildbotics-runner"

func join(ctx context.Context, m Machine, kvm func() error, token string) error {
	language := language(ctx, m.Env.Lookup)
	target := m.target()
	systemd, err := joinPlatform(target.os, language, kvm)
	if err != nil {
		return err
	}
	port, err := protocol.ParsePort(m.Env.get(protocol.PortEnv), language)
	if err != nil {
		return err
	}
	machineRoot, err := machineRoot(m.Env)
	if err != nil {
		return err
	}
	root := filepath.Join(machineRoot, "runner")
	if err := protectStorage(root, machineRoot, language); err != nil {
		return err
	}
	config, err := ci.Load("", root)
	if err != nil {
		return ci.RunnerError(err, language)
	}
	root = config.Runner.Root(root)
	if err := ProtectRunnerStorage(root, machineRoot, language, "work", "msb-home", "runtime", "member-runs"); err != nil {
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
	if _, err := target.prepareRuntime(ctx, filepath.Join(root, "runtime"), language, m.Transport); err != nil {
		return err
	}
	if systemd {
		encrypted, err := encrypt(ctx, m.LookPath, []byte(token), language, env)
		if err == nil {
			err = base.AtomicWriteMode(credential, encrypted, 0o600)
		}
		if err == nil {
			err = installSystemd(ctx, m, runnerService, port, unit, language)
		}
		if err != nil {
			return err
		}
	} else if target.os == "darwin" {
		return launchAgent(ctx, m, machineRoot, port, runnerService, "runner", token, language)
	} else {
		if len(supervisorImage) == 0 {
			return serviceError(language)
		}
		if err := m.Keychain(runnerService, account(port)).Set(token); err != nil {
			return err
		}
		if err := windowsTasks(ctx, m, machineRoot, port, "join"); err != nil {
			return err
		}
	}
	return nil
}

// Linux uses systemd and requires read/write access to /dev/kvm.
func joinPlatform(platform, language string, kvm func() error) (bool, error) {
	switch platform {
	case "linux":
		if err := kvm(); err != nil {
			return false, errors.New(base.T(language, "cli.server.runner_kvm_unavailable", "reason", err.Error()))
		}
		return true, nil
	case "windows", "darwin":
		return false, nil
	}
	return false, errors.New(base.T(language, "cli.server.runner_join_unsupported"))
}

func serviceError(language string) error {
	return errors.New(base.T(language, "cli.server.runner_service_failed"))
}

// encrypt encrypts secret for this user's service manager with systemd's
// default key (TPM2 and the host key), which needs no login to decrypt at
// boot.
func encrypt(ctx context.Context, lookPath func(string) (string, error), secret []byte, language string, env []string) ([]byte, error) {
	return encryptFor(ctx, lookPath, secret, language, env, runnerService)
}

func encryptFor(ctx context.Context, lookPath func(string) (string, error), secret []byte, language string, env []string, service string) ([]byte, error) {
	failed := func(reason string) error {
		return errors.New(base.T(language, "cli.server.runner_credential_unavailable", "reason", reason))
	}
	program, err := lookPath("systemd-creds")
	if err != nil {
		return nil, failed(err.Error())
	}
	var stdout, stderr bytes.Buffer
	cmd := base.Command(ctx, program, []string{"--user", "encrypt", "--name=" + service, "-", "-"}, env, "/")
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
func installSystemd(ctx context.Context, m Machine, service string, port int, unit, language string) error {
	dir := m.Env.get("XDG_CONFIG_HOME")
	if !filepath.IsAbs(dir) {
		if dir = base.UserHome(m.Env.Lookup); dir == "" {
			return serviceError(language)
		}
		dir = filepath.Join(dir, ".config")
	}
	name := service + "-" + strconv.Itoa(port) + ".service"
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
	return userUnit(executable, port, machineRoot, credential, runnerService, "runner")
}

func userUnit(executable string, port int, machineRoot, credential, service, command string) (string, bool) {
	plain := func(path string) bool {
		return utf8.ValidString(path) && !strings.ContainsFunc(path, unicode.IsControl)
	}
	quoted := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%")
	if !plain(executable) || !plain(machineRoot) || !plain(credential) {
		return "", false
	}
	return fmt.Sprintf(`[Unit]
Description=GuildBotics %[6]s (port %[1]d)
After=hub-forward.service
StartLimitIntervalSec=0

[Service]
Type=exec
Environment="GUILDBOTICS_SERVER_PORT=%[1]d"
Environment="GUILDBOTICS_HOME=%[2]s"
UnsetEnvironment=GUILDBOTICS_RUNNER_TOKEN
LoadCredentialEncrypted=%[3]s:%[4]s
ExecStart=/usr/bin/env -- "%[5]s" %[6]s
RestartPreventExitStatus=77
Restart=always
RestartSec=15

[Install]
WantedBy=default.target
`, port, quoted.Replace(machineRoot), service, strings.ReplaceAll(credential, "%", "%%"),
		strings.ReplaceAll(quoted.Replace(executable), "$", "$$"), command), true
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
	protected, err := protectedMachineRoot(language)
	if err != nil {
		return 1, err
	}
	if protected != "" {
		machineRoot = protected
		o.Config, o.DataDir, o.WorkDir = "", "", ""
	}
	root := filepath.Join(machineRoot, "runner")
	o.RunnerHome, o.Git, o.UserHome, o.Language, o.Transport = root, m.Env.Git, base.UserHome(m.Env.Lookup), language, m.Transport
	o.Stdout, o.Stderr = m.Stdout, m.Stderr
	target := m.target()
	joinable := target.os != ""
	code, err := runner.Configured(ctx, o, "http://127.0.0.1:"+strconv.Itoa(port), root,
		func(ctx context.Context, s *runner.Settings) error {
			root := s.RunnerHome
			if protected != "" {
				if err := secureWindowsStorage(root, language); err != nil {
					return err
				}
			}
			if protected != "" && o.Command.Kind == runner.Serve {
				s.Ready = func() error {
					exe, err := os.Executable()
					if err != nil {
						return err
					}
					if err = os.Remove(exe + ".previous"); os.IsNotExist(err) {
						return nil
					}
					return err
				}
			}
			var opened *vm.Runtime
			if needsRuntime && joinable {
				// Stopped, the runner shows as offline instead of serving without
				// its volumes and caches; its service retries until this is fixed.
				if err := ProtectRunnerStorage(root, machineRoot, language, "work", "msb-home", "runtime", "member-runs"); err != nil {
					return err
				}
				files, err := target.prepareRuntime(ctx, filepath.Join(root, "runtime"), language, m.Transport)
				if err == nil {
					opened, err = vm.OpenBuilder(ctx, s.MsbHome, files, m.Env.Lookup)
				}
				if err != nil {
					if o.Command.Kind != runner.Pull {
						if local := native.Host(root, s.UserHome, language, s.Log); local != nil && (o.Command.Kind == runner.Doctor || len(local.Inventory().Images) > 0) {
							s.RuntimeError = err
							return nil
						}
					}
					if failure, ok := errors.AsType[*vm.Failure](err); ok {
						return errors.New(failure.Text(language))
					}
					return err
				}
				s.RuntimeFiles = files
			}
			s.MemberSnapshots = []string{environment.SnapshotsDir(s.MsbHome), environment.ClaudeSnapshotsDir(s.MsbHome)}
			if joinable {
				s.MemberRuns = memberWorker(filepath.Join(root, "member-runs"), s.MsbHome, opened, s.Transport, s.Log)
			}
			return nil
		})
	if errors.Is(err, runner.ErrVersionChanged) {
		err = errors.New(base.T(language, "cli.server.runner_version_changed"))
	}
	if errors.Is(err, runner.ErrUnauthorized) {
		return 77, errors.New(base.T(language, "cli.server.machine_revoked"))
	}
	return code, ci.RunnerError(err, language)
}

// memberWorker is the runner's member-run worker over its work directory
// and the runtime home CI uses, on runtime as the runner opened it (nil
// when the command opened none).
func memberWorker(work, msbHome string, runtime *vm.Runtime, transport http.RoundTripper, log *slog.Logger) runner.MemberRuns {
	o := WorkerOptions{Root: work, VMHome: msbHome, Transport: transport, Log: log}
	guest := environment.MicroVM{Log: log}
	if runtime != nil {
		guest.Runtime = environment.LocalRuntime{Runtime: runtime}
		o.Runtime = runtime
	} else {
		o.Unavailable = errors.New("the microVM runtime is not open")
	}
	guest.Unavailable = o.Unavailable
	o.Guest = guest
	o.Images = executor.NewMicrosandbox(executor.Options{Home: msbHome, Runtime: runtime, RuntimeError: o.Unavailable,
		Runner: "member-runs", Log: log}).MemberImages()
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
	return stored(m.target().os == "linux", credentials, m.Keychain(runnerService, account(port)).Read)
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

func serviceScript(supervisor string, port int, root, mode string) string {
	return fmt.Sprintf("& {\n%s\n} %s %s %d %s\n", asset("go/internal/client/runner-service.ps1"), literal(supervisor), literal(root), port, mode)
}

// Refresh changes definitions only. Join and leave own the lifecycle of the
// running instance and the per-port stop decision.
func windowsTasks(ctx context.Context, m Machine, root string, port int, mode string) error {
	lang := language(ctx, m.Env.Lookup)
	shell, err := m.LookPath("powershell.exe")
	if err != nil {
		return err
	}
	exe := filepath.Join(root, "bin", "guildbotics-runner.exe")
	if mode != "remove" && mode != "preflight" && mode != "protected" {
		if err := cleanupOld(exe); err != nil {
			return err
		}
		data, found, err := base.ReadIfPresent(exe)
		if err != nil {
			return err
		}
		if !found {
			if err := base.AtomicWriteMode(exe, supervisorImage, 0755); err != nil {
				return err
			}
		} else if !bytes.Equal(data, supervisorImage) {
			if err := replaceExecutable(exe, supervisorImage); err != nil {
				return err
			}
		}
	}
	script := "$ErrorActionPreference='Stop'\n" + serviceScript(exe, port, root, mode)
	if mode == "refresh" {
		script += "& {\n" + string(asset("scripts/hub-forward.ps1")) + "\n} -Action refresh\n"
	}
	// Both embedded scripts together exceed the Windows command-line limit.
	cmd := base.Command(ctx, shell, []string{"-NoProfile", "-NonInteractive", "-Command", "[Console]::InputEncoding=[Text.UTF8Encoding]::new($false); & ([scriptblock]::Create([Console]::In.ReadToEnd()))"}, childEnv(m.Env.Lookup), filepath.Dir(shell))
	cmd.Stdin = strings.NewReader(script)
	cmd.Stdout, cmd.Stderr = m.Stdout, m.Stderr
	if err := cmd.Run(); err != nil {
		message := base.T(lang, "cli.server.windows_task_failed")
		if mode == "protected" || mode == "preflight" {
			message = base.T(lang, "cli.server.windows_protected_task_failed")
		}
		return fmt.Errorf("%s: %w", message, err)
	}
	return nil
}

func enrollRunner(ctx context.Context, m Machine, token string) error {
	return join(ctx, m, func() error {
		kvm, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0)
		if err == nil {
			kvm.Close()
		}
		return err
	}, token)
}

func removeRunner(ctx context.Context, m Machine, port int) error {
	lang := language(ctx, m.Env.Lookup)
	name := runnerService + "-" + strconv.Itoa(port)
	switch m.target().os {
	case "darwin":
		return launchAgent(ctx, m, "", port, runnerService, "runner", "", lang)
	case "linux":
		home := base.UserHome(m.Env.Lookup)
		if home == "" {
			return serviceError(lang)
		}
		if err := removeSystemd(ctx, m, name, home, lang); err != nil {
			return err
		}
		err := os.Remove(filepath.Join(home, ".guildbotics", "runner", name+".cred"))
		if os.IsNotExist(err) {
			return nil
		}
		return err
	case "windows":
		root, err := machineRoot(m.Env)
		if err != nil {
			return err
		}
		return errors.Join(windowsTasks(ctx, m, root, port, "remove"), m.Keychain(runnerService, account(port)).Delete())
	}
	return nil
}

func removeSystemd(ctx context.Context, m Machine, name, home, lang string) error {
	dir := m.Env.get("XDG_CONFIG_HOME")
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(home, ".config")
	}
	unit := filepath.Join(dir, "systemd", "user", name+".service")
	if _, err := os.Stat(unit); err == nil {
		if err := systemctl(ctx, m, lang, "disable", "--now", name+".service"); err != nil {
			return err
		}
		if err := os.Remove(unit); err != nil {
			return err
		}
		if err := systemctl(ctx, m, lang, "daemon-reload"); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	return nil
}
