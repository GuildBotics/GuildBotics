package runner

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/runner/executor"
	"guildbotics/go/internal/vm"
)

// CommandKind is what `guildbotics runner` does.
type CommandKind uint8

const (
	// Serve claims and runs work until the runner stops.
	Serve CommandKind = iota
	// Join joins this machine as a runner through the owner consent screen;
	// only the GuildBotics client does.
	Join
	// Register creates a runner member and prints its token once (needs the
	// owner's token).
	Register
	// Pull pulls an image into the runner's image cache (jobs never pull).
	Pull
	// Doctor shows the runtime home and whether the executor is ready.
	Doctor
)

// Command is the runner's command: Name is the member Register creates,
// Image the reference by tag Pull pulls.
type Command struct {
	Kind  CommandKind
	Name  string
	Image string
}

// NeedsRuntime is whether the command uses the microVM runtime.
func (c Command) NeedsRuntime() bool { return c.Kind == Serve || c.Kind == Pull || c.Kind == Doctor }

// Options are the runner command's arguments, its environment variables
// (GUILDBOTICS_RUNNER_URL, GUILDBOTICS_RUNNER_TOKEN,
// GUILDBOTICS_CODE_HOST_DATA_DIR), and what the entry knows of the process
// and this machine. "" is not given.
type Options struct {
	Command Command
	// URL is the base URL of the server.
	URL   string
	Token string
	// WorkDir holds the per-job work directories and the dependency cache;
	// it precedes ci.executor.work_dir of the configuration, which precedes
	// DefaultWorkDir, which precedes RunnerHome's work.
	WorkDir        string
	DefaultWorkDir string
	// Config is this machine's configuration file; DataDir the data
	// directory of the configuration.
	Config  string
	DataDir string
	// VMHome is the runtime home of the Hub's runner, which RuntimeFiles
	// (msb and libkrunfw) are placed in; "" runs with the machine's.
	VMHome       string
	RuntimeFiles fs.FS
	// RunnerHome is <machine root>/runner, absolute; Dir the working
	// directory, which a relative runtime home of the configuration is in.
	RunnerHome string
	Dir        string
	// Git is the git the runner checks the source out with, an absolute
	// path ("" when none was found).
	Git string
	// Transport carries the requests to the server, through the proxy the
	// entry chose; nil is one without a proxy.
	Transport      http.RoundTripper
	Log            *slog.Logger
	Stdout, Stderr io.Writer
}

// NeedsToken is whether the command needs a runner token it was not given:
// only serving claims needs one.
func (o *Options) NeedsToken() bool { return o.Command.Kind == Serve && o.Token == "" }

// Settings are what the runner process needs, resolved from the options and
// the optional configuration.
type Settings struct {
	URL   string
	Token string
	// WorkDir holds the per-job work directories and the dependency cache.
	WorkDir string
	// MsbHome is the machine's runtime home, absolute.
	MsbHome  string
	IdleWait time.Duration
	// MemberRuns runs the member runs the runner takes; nil takes none.
	MemberRuns MemberRuns
	// MemberSnapshots is the directory of member snapshots whose images the
	// runner keeps.
	MemberSnapshots string
	// VMHome and RuntimeFiles are those of Options.
	VMHome       string
	RuntimeFiles fs.FS
	Git          string
	Transport    http.RoundTripper
	Log          *slog.Logger
}

// NewSettings resolves the settings of o for the server at url, with the
// configuration config (nil when none was read).
func NewSettings(o Options, url string, config *ci.ConfigFile) (*Settings, error) {
	normalized, err := ci.NormalizeBaseURL(url)
	if err != nil {
		return nil, err
	}
	configured := ci.DefaultConfig()
	if config != nil {
		configured = config.CI
	}
	workDir := o.WorkDir
	switch {
	case workDir != "":
	case configured.Executor.WorkDir != nil:
		workDir = *configured.Executor.WorkDir
	case o.DefaultWorkDir != "":
		workDir = o.DefaultWorkDir
	default:
		workDir = filepath.Join(o.RunnerHome, "work")
	}
	home := filepath.Join(o.RunnerHome, "msb-home")
	if configured.Microsandbox.Home != nil {
		home = *configured.Microsandbox.Home
	}
	if !filepath.IsAbs(home) {
		home = filepath.Join(o.Dir, home)
	}
	log := o.Log
	if log == nil {
		log = slog.Default()
	}
	return &Settings{
		URL: normalized, Token: o.Token, WorkDir: workDir, MsbHome: home, IdleWait: DefaultIdleWait,
		VMHome: o.VMHome, RuntimeFiles: o.RuntimeFiles, Git: o.Git, Transport: o.Transport, Log: log,
	}, nil
}

// microsandbox is the executor that labels its microVMs with runner, over
// the runtime of this process (nil when it could not be opened).
func (s *Settings) microsandbox(ctx context.Context, runner string) (*executor.Microsandbox, *vm.Runtime) {
	home, snapshots := s.MsbHome, s.MemberSnapshots
	if s.VMHome != "" {
		home, snapshots = s.VMHome, ""
	}
	runtime, err := vm.Open(ctx, home, s.RuntimeFiles)
	if err != nil && s.VMHome != "" {
		s.Log.Warn("installing the Hub runtime failed: " + err.Error())
	}
	return executor.NewMicrosandbox(executor.Options{
		Home: home, Runtime: runtime, RuntimeError: err, Runner: runner, Snapshots: snapshots,
		Git: s.Git, GitEnv: GitEnv(os.DevNull, nil), Log: s.Log,
	}), runtime
}

// api is the runner API, which needs the runner's token.
func (s *Settings) api() (*API, error) {
	if s.Token == "" {
		return nil, errors.New("a runner token is needed: pass --token or set GUILDBOTICS_RUNNER_TOKEN (`guildbotics runner register`)")
	}
	return NewAPI(s.URL, s.Token, s.Transport), nil
}

// Run runs the runner command of o: url and dataDir are the server's on
// this machine, used when o names none, and ownerToken gives the owner's
// token for Register. Returns the exit code.
func Run(ctx context.Context, o Options, url, dataDir string, ownerToken func(context.Context) (string, error)) (int, error) {
	return Configured(ctx, o, url, dataDir, ownerToken, nil)
}

// Configured is Run, letting configure (when set) install the client's
// runtime and attach a member worker using the same runtime home as CI.
func Configured(ctx context.Context, o Options, url, dataDir string, ownerToken func(context.Context) (string, error),
	configure func(context.Context, *Settings) error) (int, error) {
	if o.DataDir != "" {
		dataDir = o.DataDir
	}
	// A configuration named explicitly has to be read for its machine
	// settings.
	var config *ci.ConfigFile
	loaded, err := ci.Load(o.Config, dataDir)
	if err == nil {
		config = &loaded
	} else if o.Config != "" {
		return 1, err
	}
	if o.URL != "" {
		url = o.URL
	}
	settings, err := NewSettings(o, url, config)
	if err != nil {
		return 1, err
	}
	if configure != nil {
		if err := configure(ctx, settings); err != nil {
			return 1, err
		}
	}
	switch o.Command.Kind {
	case Join:
		err = message("Join requires the GuildBotics client")
	case Register:
		var token string
		if token, err = ownerToken(ctx); err == nil {
			err = RegisterMember(ctx, settings.URL, token, o.Command.Name, o.Transport, o.Stdout)
		}
	case Pull:
		err = PullImage(ctx, settings, o.Command.Image, o.Stderr)
	case Doctor:
		return CheckExecutor(ctx, settings, o.Stdout)
	default:
		err = ServeClaims(ctx, settings)
	}
	if err != nil {
		return 1, err
	}
	return 0, nil
}

// errorMessage is the message of the Hub's error reply body.
func errorMessage(body []byte) (string, bool) {
	var reply struct {
		Error struct {
			Message any `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &reply)
	message, ok := reply.Error.Message.(string)
	return message, ok
}

// RegisterMember creates the runner member name at the server at url and
// prints its token once to stdout.
func RegisterMember(ctx context.Context, url, ownerToken, name string, transport http.RoundTripper, stdout io.Writer) error {
	client := newClient(transport)
	call := func(path string, body any) (*http.Response, []byte, error) {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url+"/api/v1"+path, bytes.NewReader(data))
		if err != nil {
			return nil, nil, err
		}
		req.Header.Set("Authorization", "Bearer "+ownerToken)
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			return nil, nil, withoutURL(err)
		}
		defer resp.Body.Close()
		reply, _ := io.ReadAll(resp.Body)
		return resp, reply, nil
	}
	resp, reply, err := call("/members", map[string]string{"name": name, "kind": "runner"})
	if err != nil {
		return fmt.Errorf("the server is not reachable at %s: %w", url, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		message, ok := errorMessage(reply)
		if !ok {
			message = "failed"
		}
		return fmt.Errorf("creating runner member %s: %s", name, message)
	}
	if _, reply, err = call("/members/"+ci.EncodeSegment(name)+"/tokens", map[string]string{"label": "runner"}); err != nil {
		return err
	}
	var created map[string]any
	if err := json.Unmarshal(reply, &created); err != nil {
		return base.ResponseDecodeError("", "Hub runner registration", err)
	}
	token, ok := created["token"].(string)
	if !ok {
		return errors.New("the service did not return a token")
	}
	_, err = fmt.Fprintln(stdout, token)
	return err
}

// PullImage pulls image, a reference by tag, into the runner's image cache,
// telling stderr when it waits for another pull or load.
func PullImage(ctx context.Context, s *Settings, image string, stderr io.Writer) error {
	if !ci.ValidImage(image) {
		return fmt.Errorf("'%s' is not an image reference by tag ([registry/]name[:tag])", image)
	}
	ms, _ := s.microsandbox(ctx, "pull")
	lock, err := ms.LockImages(ctx, true, func() {
		fmt.Fprintln(stderr, "waiting for another image pull or load to finish")
	})
	if err != nil {
		return err
	}
	err = ms.Pull(ctx, image)
	lock.Release()
	if err != nil {
		return err
	}
	ms.Collect(ctx)
	return nil
}

// CheckExecutor shows the runtime home and whether the executor is ready:
// 0 when it is, else 1.
func CheckExecutor(ctx context.Context, s *Settings, stdout io.Writer) (int, error) {
	ms, _ := s.microsandbox(ctx, "doctor")
	health := ms.Health(ctx)
	state := "ready"
	if !health.Ready {
		state = "unavailable"
	}
	if health.Detail != "" {
		state += " (" + health.Detail + ")"
	}
	_, err := fmt.Fprintf(stdout, "runtime: SDK (msb %s)\nMSB_HOME: %s\nwork directory: %s\nexecutor: %s\n",
		vm.Version(), ms.Home(), s.WorkDir, state)
	if err != nil || !health.Ready {
		return 1, err
	}
	return 0, nil
}

// ServeClaims serves the Hub's claims as its runner member until the token
// is refused, the Hub's version changes (ErrVersionChanged), or ctx ends.
func ServeClaims(ctx context.Context, s *Settings) error {
	api, err := s.api()
	if err != nil {
		return err
	}
	me, err := api.Me(ctx)
	if err != nil {
		return fmt.Errorf("cannot reach the GuildBotics server at %s: %w", s.URL, err)
	}
	fields, _ := me.(map[string]any)
	if kind := fields["kind"]; kind != "runner" {
		shown, _ := base.CompactJSON(kind)
		return fmt.Errorf("the token belongs to a %s member; the runner needs a runner member's token (`guildbotics runner register`)", shown)
	}
	name, ok := fields["name"].(string)
	if !ok {
		name = "runner"
	}
	lock, err := base.TryLock(filepath.Join(s.WorkDir, "runner.lock"))
	if err != nil {
		return err
	}
	if lock == nil {
		return fmt.Errorf("another runner uses %s; give each runner its own --work-dir", s.WorkDir)
	}
	defer lock.Release()
	runner := NewRunner(api, s.WorkDir, s.Git)
	runner.IdleWait, runner.MemberRuns, runner.Log = s.IdleWait, s.MemberRuns, s.Log
	s.Log.Info(fmt.Sprintf("runner %s serving %s (work directory %s)", name, s.URL, s.WorkDir))
	ms, runtime := s.microsandbox(ctx, name)
	err = runner.Serve(ctx, ms)
	if runtime != nil {
		runtime.Drain(context.WithoutCancel(ctx))
	}
	return err
}
