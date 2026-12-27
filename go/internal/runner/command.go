package runner

import (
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
	"guildbotics/go/internal/runner/native"
	"guildbotics/go/internal/vm"
)

// CommandKind is what `guildbotics runner` does.
type CommandKind uint8

const (
	// Serve claims and runs work until the runner stops.
	Serve CommandKind = iota
	// Pull pulls an image into the runner's image cache (jobs never pull).
	Pull
	// Doctor shows the runtime home and whether the executor is ready.
	Doctor
)

// Image the reference by tag Pull pulls.
type Command struct {
	Kind  CommandKind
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
	// WorkDir overrides the CI work and dependency cache path for this invocation.
	WorkDir string
	// Config is this machine's configuration file; DataDir the data
	// directory of the configuration.
	Config       string
	DataDir      string
	RuntimeFiles fs.FS
	// RunnerHome is the default absolute runner data directory.
	RunnerHome string
	// Git is the git the runner checks the source out with, an absolute
	// path ("" when none was found).
	Git string
	// UserHome is the home directory of the user the runner runs as.
	UserHome string
	// Language is the language of what the runner tells the owner.
	Language string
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
	RunnerHome string
	URL        string
	Token      string
	// WorkDir holds the per-job work directories and the dependency cache.
	WorkDir string
	// MsbHome is the machine's runtime home, absolute.
	MsbHome  string
	IdleWait time.Duration
	// MemberRuns runs the member runs the runner takes; nil takes none.
	MemberRuns MemberRuns
	// MemberSnapshots is the directory of member snapshots whose images the
	// runner keeps.
	MemberSnapshots []string
	RuntimeFiles    fs.FS
	RuntimeError    error
	Ready           func() error
	Git             string
	UserHome        string
	Language        string
	Transport       http.RoundTripper
	Log             *slog.Logger
}

func newSettings(o Options, url string, config ci.RunnerConfig) (*Settings, error) {
	normalized, err := ci.NormalizeBaseURL(url)
	if err != nil {
		return nil, err
	}
	root := config.Root(o.RunnerHome)
	workDir := o.WorkDir
	if workDir == "" {
		workDir = filepath.Join(root, "work")
	}
	home := filepath.Join(root, "msb-home")
	log := o.Log
	if log == nil {
		log = slog.Default()
	}
	return &Settings{
		URL: normalized, Token: o.Token, WorkDir: workDir, MsbHome: home, IdleWait: DefaultIdleWait,
		RunnerHome: root, RuntimeFiles: o.RuntimeFiles, Git: o.Git, UserHome: o.UserHome, Language: o.Language, Transport: o.Transport, Log: log,
	}, nil
}

// microsandbox is the executor that labels its microVMs with runner, over
// the runtime of this process (nil when it could not be opened).
func (s *Settings) microsandbox(ctx context.Context, runner string) (*executor.Microsandbox, *vm.Runtime) {
	var runtime *vm.Runtime
	err := s.RuntimeError
	if err == nil {
		runtime, err = vm.Open(ctx, s.MsbHome, s.RuntimeFiles)
	}
	if err != nil {
		s.Log.Warn("installing the runtime failed: " + err.Error())
	}
	return executor.NewMicrosandbox(executor.Options{
		Home: s.MsbHome, Runtime: runtime, RuntimeError: err, Runner: runner, Snapshots: s.MemberSnapshots,
		Git: s.Git, GitEnv: GitEnv(os.DevNull, nil), Log: s.Log,
	}), runtime
}

// api is the runner API, which needs the runner's token.
func (s *Settings) api() (*API, error) {
	if s.Token == "" {
		return nil, errors.New("a runner token is needed: pass --token or set GUILDBOTICS_RUNNER_TOKEN")
	}
	return NewAPI(s.URL, s.Token, s.Transport), nil
}

// Run runs the runner command of o: url and dataDir are the server's on
// this machine, used when o names none.
func Run(ctx context.Context, o Options, url, dataDir string) (int, error) {
	return Configured(ctx, o, url, dataDir, nil)
}

// Configured is Run, letting configure (when set) install the client's
// runtime and attach a member worker using the same runtime home as CI.
// A serving runner that ctx stops (a service stop, an interrupt) ends
// cleanly: 0 without an error, so its service does not show as failed.
func Configured(ctx context.Context, o Options, url, dataDir string,
	configure func(context.Context, *Settings) error) (code int, err error) {
	defer func() {
		if err != nil && o.Command.Kind == Serve && ctx.Err() != nil {
			code, err = 0, nil
		}
	}()
	if o.DataDir != "" {
		dataDir = o.DataDir
	}
	config, err := ci.Load(o.Config, dataDir)
	if err != nil {
		return 1, err
	}
	if o.URL != "" {
		url = o.URL
	}
	settings, err := newSettings(o, url, config.Runner)
	if err != nil {
		return 1, err
	}
	if configure != nil {
		if err := configure(ctx, settings); err != nil {
			return 1, err
		}
	}
	switch o.Command.Kind {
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
	if local := native.Host(s.RunnerHome, s.UserHome, s.Language, s.Log); err == nil && local != nil {
		name, dir, _ := local.Location()
		inventory := local.Inventory()
		health.Ready = health.Ready || len(inventory.Images) > 0
		state := "unavailable (" + inventory.Detail + ")"
		if len(inventory.Images) > 0 {
			state = "ready"
			for _, image := range inventory.Images {
				state += "; " + image.Reference + " " + image.Digest
			}
			if inventory.Detail != "" {
				state += "; " + inventory.Detail
			}
		}
		_, err = fmt.Fprintf(stdout, "%s directory: %s\n%s: %s\n", name, dir, name, state)
	}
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
		return fmt.Errorf("the token belongs to a %s member; the runner needs a runner member's token", shown)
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
	runner.SyncImages = func(ctx context.Context) error { return api.SyncImages(ctx, ms) }
	runner.diskRoots = []string{s.MsbHome, s.WorkDir}
	current := executor.Executor(ms)
	if local := native.Host(s.RunnerHome, s.UserHome, s.Language, s.Log); local != nil {
		_, _, storage := local.Location()
		runner.diskRoots = append(runner.diskRoots, storage)
		current = WithNative(ms, local)
	}
	if s.Ready != nil {
		err = s.Ready()
	}
	if err == nil {
		err = runner.Serve(ctx, current)
	}
	if runtime != nil {
		runtime.Drain(context.WithoutCancel(ctx))
	}
	return err
}
