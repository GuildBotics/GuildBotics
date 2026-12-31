package toollogin

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/host"
	"guildbotics/go/internal/vm"
)

// Private runs a sealed-credential operation inside a dedicated microVM.
type Private func(context.Context, vm.Boot, vm.Process, map[string][]byte, []string, vm.Dialogue) (vm.PrivateSession, error)

// Service uses the machine's sealed credentials and its isolated runtime.
type Service struct {
	Data, Package string
	Keychain      config.Keychain
	Log           *slog.Logger
	// Prepare finds the workspace's ready snapshot with the tool named, and
	// the device resources, for a login.
	Prepare func(ctx context.Context, workspace, tool string) (vm.Boot, Private, error)
	// ClaudeMachines are how Claude Code stands on the machines chosen for it;
	// nil when only the Hub's server knows.
	ClaudeMachines func(readers bool) ([]environment.ClaudeMachine, error)

	loansMu sync.Mutex
	loans   map[string]*activeLoans
}

// Overlapping turns share the identity of the last refreshed login, even
// when one opens the vault after another has already saved the rotation.
type activeLoans struct {
	count int // protected by Service.loansMu
	mu    sync.Mutex
	fresh [sha256.Size]byte
}

func (s *Service) join(t Tool) *activeLoans {
	s.loansMu.Lock()
	defer s.loansMu.Unlock()
	if s.loans == nil {
		s.loans = make(map[string]*activeLoans)
	}
	if s.loans[t.Name] == nil {
		s.loans[t.Name] = &activeLoans{}
	}
	group := s.loans[t.Name]
	group.count++
	return group
}

func (s *Service) leave(t Tool) {
	s.loansMu.Lock()
	defer s.loansMu.Unlock()
	group := s.loans[t.Name]
	group.count--
	if group.count == 0 {
		delete(s.loans, t.Name)
	}
}

func (s *Service) device() config.DeviceKey {
	return config.DeviceKey{MachineRoot: filepath.Dir(s.Data), Keychain: s.Keychain}
}

func (s *Service) toolDir(t Tool) string { return filepath.Join(s.Data, "agent_environment", t.Name) }

func (s *Service) vault(t Tool) (string, string) {
	return filepath.Join(s.toolDir(t), "login.sealed"), t.Name + ":default:" + t.Provision.Broker.Format
}

func (s *Service) command(t Tool) string {
	return base.ManagedCLICommand(base.ManagedCLI(filepath.Dir(s.Data)), "environment", "login", t.Name)
}

func (s *Service) problem(t Tool, lang, name string) error {
	switch name {
	case "credentials_missing", "authentication_failed", "credentials_unavailable", "credentials_corrupt", "refresh_failed", "login_refused":
		name += "_browser"
	}
	return host.LoginRefusal(base.T(lang, "intelligences.agent_environment.tool."+name, "tool", t.Label, "command", s.command(t)))
}

// kept refuses to keep, use or renew a login of a tool the Hub keeps none of.
func (t Tool) kept() error {
	if t.Kept() {
		return nil
	}
	return &vm.Failure{Key: "intelligences.agent_environment.tool.own_login", Params: []string{"tool", t.Label, "command", ownLoginCommand}}
}

// ownLoginCommand signs Claude Code in on the machine it is run on.
const ownLoginCommand = "guildbotics environment login claude --local"

// Status is the tool's login state visible to the owner.
type Status struct {
	Name                 string            `json:"name"`
	Provisioned          bool              `json:"provisioned"`
	Saved                bool              `json:"saved"`
	Credentials          string            `json:"credentials"`
	AuthenticationFailed bool              `json:"authentication_failed"`
	LoginCommand         string            `json:"login_command"`
	Usage                map[string]string `json:"usage"`
	// Machines are how a tool that signs in by itself stands on each machine.
	Machines []environment.ClaudeMachine `json:"machines"`
}

// Status reads the same credential vault the tool would use.
func (s *Service) Status(t Tool) Status {
	provisioned, unchecked := t.Provision.Package != "" || t.Provision.Install != "", map[string]string{"state": "unchecked"}
	if !t.Kept() {
		status := Status{Name: t.Name, Provisioned: provisioned, Credentials: "own", LoginCommand: ownLoginCommand, Usage: unchecked}
		if s.ClaudeMachines != nil {
			var err error
			if status.Machines, err = s.ClaudeMachines(false); err != nil {
				status.Credentials = "unavailable"
			}
		}
		return status
	}
	file, label := s.vault(t)
	state := config.CredentialsStatus(s.device(), file, label, s.command(t))
	if state.Saved {
		files, _, err := config.UnsealCredentials(s.device(), file, label)
		if _, _, invalid := t.access(files); err != nil || invalid != nil {
			state.Saved, state.State = false, "corrupt"
		}
		eraseFiles(files)
	}
	info, err := os.Stat(filepath.Join(s.toolDir(t), "authentication-failed"))
	return Status{
		Name: t.Name, Provisioned: provisioned,
		Saved: state.Saved, Credentials: state.State, LoginCommand: state.LoginCommand,
		AuthenticationFailed: err == nil && info.Mode().IsRegular(), Usage: unchecked,
	}
}

// Allowed is why the tool is not used on machine, "" for any it may start on,
// by its terms or the person's choice; nil when it is.
func (s *Service) Allowed(machine string, t Tool) error {
	choices, err := s.Choices()
	if err != nil {
		return err
	}
	return choices.Allowed(machine, t.Name, t.Label)
}

// Choices are the person's choices of the tools, under the package's terms.
func (s *Service) Choices() (*environment.Choices, error) {
	return environment.ReadChoices(s.Data, s.Package)
}

// Choose replaces what the person chose of the tool.
func (s *Service) Choose(t Tool, request environment.ChoiceRequest) error {
	return environment.Choose(s.Data, s.Package, t.Name, t.Label, request)
}

// Refusal is why the tool cannot start a turn on this device, said in lang: it
// is not allowed or not provisioned, or its login is missing or unreadable; ""
// when it can. A past turn's failed authentication only guides.
func (s *Service) Refusal(t Tool, lang string) string {
	return s.refusal(t, s.Status(t), lang)
}

func (s *Service) refusal(t Tool, status Status, lang string) string {
	if err := s.Allowed("", t); err != nil {
		return environment.Spoken(err, lang)
	}
	reason := ""
	switch {
	case !status.Provisioned:
		reason = "not_provisioned"
	case status.Credentials == "locked", status.Credentials == "unavailable", status.Credentials == "corrupt":
		reason = "credentials_" + status.Credentials
	case !t.Kept():
		if len(status.Machines) == 0 || slices.ContainsFunc(status.Machines, func(m environment.ClaudeMachine) bool {
			return m.State == environment.ClaudeReady || m.State == environment.ClaudePreparing || m.State == ""
		}) {
			return ""
		}
		return environment.ClaudeUnready(status.Machines).Render(lang)
	case !status.Saved:
		reason = "credentials_missing"
	default:
		return ""
	}
	return s.problem(t, lang, reason).Error()
}

// DisplayProblem includes a previous authentication failure without blocking a retry.
func (s *Service) DisplayProblem(t Tool, status Status, lang string) string {
	if reason := s.refusal(t, status, lang); reason != "" {
		return reason
	}
	if status.AuthenticationFailed {
		return s.problem(t, lang, "authentication_failed").Error()
	}
	return ""
}

// Outcome updates the device-local refusal marker for the provisioned tool.
func (s *Service) Outcome(t Tool, failed bool) error {
	file := filepath.Join(s.toolDir(t), "authentication-failed")
	if failed {
		return base.AtomicWriteMode(file, []byte("authentication failed\n"), 0o600)
	}
	if err := os.Remove(file); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func eraseFiles(files config.CredentialFiles) {
	for _, data := range files {
		clear(data)
	}
}

func (s *Service) open(t Tool) (config.CredentialFiles, error) {
	file, label := s.vault(t)
	files, found, err := config.UnsealCredentials(s.device(), file, label)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fs.ErrNotExist
	}
	return files, nil
}

const lockTimeout = 270 * time.Second

// signIn names, among the sealed files, a value of its own for each time the
// person signs in, which renewals of that login keep. It tells a turn whether
// what is saved is still the login it began with: the accounts of a login
// cannot be told apart in a way that holds for every tool.
const signIn = "sign-in"

func (s *Service) seal(t Tool, files config.CredentialFiles, id []byte) error {
	if _, _, err := t.access(files); err != nil {
		return err
	}
	file, label := s.vault(t)
	auth := t.Provision.Auth
	return config.SealCredentials(s.device(), file, label, config.CredentialFiles{auth: files[auth], signIn: id})
}

// run starts the tool in its private microVM, for its login, its refresh or
// its usage: none of them starts a tool the person did not choose.
func (s *Service) run(ctx context.Context, workspace string, t Tool, files config.CredentialFiles, argv []string, d vm.Dialogue) (vm.PrivateSession, error) {
	if err := s.Allowed("", t); err != nil {
		return vm.PrivateSession{}, err
	}
	if d.Output == nil {
		d.Output = func([]byte) {}
	}
	if s.Prepare == nil || len(argv) == 0 {
		return vm.PrivateSession{}, &vm.Failure{Key: "intelligences.inference.secret_unavailable"}
	}
	boot, run, err := s.Prepare(ctx, workspace, t.Name)
	if err != nil {
		return vm.PrivateSession{}, err
	}
	provision := t.Provision
	root := t.guestRoot(environment.GuestHome)
	boot.Mounts = []vm.Mount{
		{Guest: environment.GuestHome}, {Guest: root},
		{Guest: environment.CodeRoot, Host: s.Package, Readonly: true},
	}
	boot.Network.Unrestricted = d.Interactive
	boot.Network.LocalNetwork, boot.Network.HostPorts = false, nil
	if d.Interactive {
		boot.Network.Domains = nil
	} else {
		boot.Network.Domains = provision.Domains
	}
	env := map[string]string{"HOME": environment.GuestHome, "PYTHONPATH": environment.CodeRoot, "AGNO_TELEMETRY": "false"}
	if provision.RootEnv != "" {
		env[provision.RootEnv] = root
	}
	if provision.AuthEnv != "" {
		env[provision.AuthEnv] = path.Join(root, provision.Auth)
	}
	injected := make(map[string][]byte, len(files))
	for name, data := range files {
		if name == provision.Auth {
			injected[path.Join(root, name)] = data
		}
	}
	capture := []string{path.Join(root, provision.Auth)}
	if d.Interactive {
		for _, item := range provision.Persisted {
			if !strings.HasSuffix(item, "/") {
				capture = append(capture, path.Join(root, item))
			}
		}
	}
	result, err := run(ctx, boot, vm.Process{Argv: argv, Cwd: environment.GuestHome, Env: env}, injected, capture, d)
	if err != nil {
		return vm.PrivateSession{}, err
	}
	for _, file := range capture {
		if data, ok := result.Files[file]; ok {
			delete(result.Files, file)
			result.Files[strings.TrimPrefix(file, root+"/")] = data
		}
	}
	return result, nil
}

// Login captures an interactive account login without recording its output.
func (s *Service) Login(ctx context.Context, workspace string, t Tool, lang string, d vm.Dialogue) error {
	if err := t.kept(); err != nil {
		return err
	}
	begun, err := s.deletion(t)
	if err != nil {
		return s.problem(t, lang, "login_not_saved")
	}
	d.Interactive = true
	result, err := s.run(ctx, workspace, t, nil, t.Provision.Login, d)
	defer eraseFiles(result.Files)
	if err != nil {
		return err
	}
	if result.FilesErr != nil || result.EndedErr != nil || result.Ended.Code != 0 {
		return s.problem(t, lang, "login_incomplete")
	}
	if _, _, err := t.access(result.Files); err != nil {
		return s.problem(t, lang, "login_not_an_account")
	}
	file, _ := s.vault(t)
	held, err := config.HoldCredentials(file, lockTimeout)
	if err != nil {
		return s.problem(t, lang, "login_not_saved")
	}
	defer held.Release()
	if err := ctx.Err(); err != nil {
		return err // Cancelled after the files were read back, or while waiting.
	}
	if last, err := s.deletion(t); err != nil {
		return s.problem(t, lang, "login_not_saved")
	} else if last != begun {
		return s.problem(t, lang, "login_deleted")
	}
	for _, name := range t.Provision.Persisted {
		if data, found := result.Files[name]; found {
			path := filepath.Join(s.toolDir(t), t.Provision.Root, filepath.FromSlash(name))
			if _, _, err := base.ReadHostFileIfPresent(path); err != nil {
				return s.problem(t, lang, "login_not_saved")
			}
			if err := base.AtomicWriteMode(path, data, 0o600); err != nil {
				return s.problem(t, lang, "login_not_saved")
			}
		}
	}
	if err := s.Outcome(t, false); err != nil {
		return s.problem(t, lang, "login_not_saved")
	}
	// Last, so that a login told not to be saved is not.
	if err := s.seal(t, result.Files, []byte(rand.Text())); err != nil {
		return s.problem(t, lang, "login_not_saved")
	}
	return nil
}

// deleteWait lets a turn record its outcome. A reading of the usage or a
// renewal takes longer, and the person is told to try again after it.
const deleteWait = time.Second

// ErrBusy is a login that is being renewed, read for its usage or saved.
var ErrBusy = errors.New("the login is in use")

func (s *Service) deletionFile(t Tool) string { return filepath.Join(s.toolDir(t), "login-deleted") }

// deletion names the last deletion of the tool's login, "" before any. It stays
// when another login is saved, so that a login or a turn under way, in whatever
// process, can tell that it began before.
func (s *Service) deletion(t Tool) (string, error) {
	data, _, err := base.ReadHostFileIfPresent(s.deletionFile(t))
	return string(data), err
}

// Delete removes the login the Hub keeps of the tool, chosen or not, and ends
// the turns and the logins under way. The lock keeps whoever may save one from
// doing so afterwards. What the provider has of the login stays.
func (s *Service) Delete(t Tool) error {
	file, _ := s.vault(t)
	held, err := config.HoldCredentials(file, deleteWait)
	if _, busy := errors.AsType[*base.LockTimeoutError](err); busy {
		return ErrBusy
	}
	if err != nil {
		return err
	}
	defer held.Release()
	// Named before the removal, so that a disk that refuses leaves the login as
	// it was, and anew after it: a turn that begins in between, which takes no
	// lock, may have read the first name and then the login.
	name := func() error { return base.AtomicWriteMode(s.deletionFile(t), []byte(rand.Text()), 0o600) }
	if err := name(); err != nil {
		return err
	}
	if err := os.Remove(file); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := name(); err != nil {
		return err
	}
	return s.Outcome(t, false)
}

func quiet(argv []string, reply bool) []string {
	script := "exec \"$@\" >/dev/null 2>&1"
	if reply {
		script = "exec \"$@\" 2>/dev/null"
	}
	return append([]string{"sh", "-c", script, "sh"}, argv...)
}

// Usage probes the account in a private microVM. A rotated credential is
// sealed even when the probe did not report usage successfully.
func (s *Service) Usage(ctx context.Context, workspace string, t Tool, lang string) (map[string]any, error) {
	if err := cmp.Or(ctx.Err(), t.kept()); err != nil {
		return nil, err
	}
	file, label := s.vault(t)
	login, err := config.OpenLogin(s.device(), file, label, lockTimeout)
	if err != nil {
		return nil, s.problem(t, lang, "credentials_unavailable")
	}
	defer login.Close()
	before, _, err := t.access(login.Files)
	if err != nil {
		return nil, s.problem(t, lang, "credentials_missing")
	}
	argv := quiet([]string{"/opt/guildbotics/venv/bin/python", "-B", "-m", "guildbotics.guest.usage_probe", t.Name}, true)
	result, err := s.run(ctx, workspace, t, login.Files, argv, vm.Dialogue{})
	defer eraseFiles(result.Files)
	if err != nil {
		return nil, err
	}
	if result.FilesErr != nil {
		_ = s.Outcome(t, true)
		return nil, s.problem(t, lang, "refresh_failed")
	}
	after, _, err := t.access(result.Files)
	if err != nil || before != after && s.seal(t, result.Files, login.Files[signIn]) != nil {
		_ = s.Outcome(t, true)
		return nil, s.problem(t, lang, "refresh_failed")
	}
	if result.EndedErr != nil || result.Ended.Code != 0 {
		return nil, s.problem(t, lang, "login_refused")
	}
	var parsed map[string]any
	if err := json.Unmarshal(result.Ended.Reply, &parsed); err != nil {
		return nil, host.LoginRefusal(base.ResponseDecodeError(lang, t.Name+" usage probe", err).Error())
	}
	if !usageReported(t, parsed) {
		return nil, s.problem(t, lang, "credentials_unavailable")
	}
	return parsed, s.Outcome(t, false)
}

func usageReported(t Tool, result map[string]any) bool {
	windows, _ := result["windows"].([]any)
	credits, _ := result["reset_credits"].(map[string]any)
	available, _ := credits["available_count"].(float64)
	return len(windows) > 0 || result["limit_reached"] == true || t.Name == "codex" && available > 0
}

func recentlyValid(expiry, now time.Time) bool {
	return expiry.IsZero() || !expiry.Before(now.Add(5*time.Minute))
}

func (s *Service) refresh(ctx context.Context, workspace string, t Tool, stale string, id []byte, group *activeLoans) (config.CredentialFiles, error) {
	// A disconnected provider request cannot interrupt capture or sealing.
	ctx = context.WithoutCancel(ctx)
	file, label := s.vault(t)
	login, err := config.OpenLogin(s.device(), file, label, lockTimeout)
	if err != nil {
		return nil, err
	}
	defer login.Close()
	if !bytes.Equal(login.Files[signIn], id) {
		return nil, errChanged
	}
	current, expiry, err := t.access(login.Files)
	if err != nil {
		return nil, err
	}
	if current != stale && recentlyValid(expiry, time.Now()) {
		return config.CredentialFiles{t.Provision.Auth: slices.Clone(login.Files[t.Provision.Auth])}, nil
	}
	handed, err := t.expired(login.Files)
	if err != nil {
		return nil, err
	}
	result, err := s.run(ctx, workspace, t, handed, quiet(t.Provision.Broker.Refresh, false), vm.Dialogue{})
	if err != nil {
		return nil, err
	}
	if result.FilesErr != nil {
		eraseFiles(result.Files)
		_ = s.Outcome(t, true)
		return nil, result.FilesErr
	}
	after, _, err := t.access(result.Files)
	sent, _, _ := t.access(handed)
	if err == nil && after == sent {
		eraseFiles(result.Files)
		return nil, errLogin
	}
	if err == nil {
		group.mu.Lock()
		err = s.seal(t, result.Files, login.Files[signIn])
		if err == nil {
			group.fresh = sha256.Sum256(result.Files[t.Provision.Auth])
		}
		group.mu.Unlock()
	}
	if err != nil {
		eraseFiles(result.Files)
		_ = s.Outcome(t, true)
		return nil, errLogin
	}
	return result.Files, nil
}

// CopyLogins authenticates every saved login with its catalog label before
// resealing. What an earlier version kept of a tool that signs in by itself is
// left where it is, unread.
func CopyLogins(from, to string, old, next config.DeviceKey, invalid error) error {
	dir := filepath.Join(from, "agent_environment")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			if entry.Type()&fs.ModeSymlink != 0 {
				return invalid
			}
			continue
		}
		tool, ok := Find(entry.Name())
		if ok && !tool.Kept() {
			continue
		}
		path := filepath.Join(dir, entry.Name(), "login.sealed")
		if info, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil || !info.Mode().IsRegular() {
			return invalid
		}
		if !ok {
			return invalid
		}
		dest, label := (&Service{Data: to}).vault(tool)
		files, ok, err := config.UnsealCredentials(old, path, label)
		if err != nil || !ok {
			return invalid
		}
		if err := config.SealCredentials(next, dest, label, files); err != nil {
			return err
		}
	}
	return nil
}
