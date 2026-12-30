package environment

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/vm"
)

const (
	claudeKeys = "intelligences.agent_environment.claude."
	// claudeCheckTimeout is how long asking the CLI for its login may take, and
	// claudeLoginTimeout the person's login: both with the wait for the disk,
	// which a run may use, and the microVM's boot.
	claudeCheckTimeout = 5 * time.Minute
	claudeLoginTimeout = 30 * time.Minute
)

// ClaudeState is how the official Claude Code's login on this machine stands
// for the contract the person chose.
type ClaudeState string

const (
	// ClaudeNotSetUp is a machine nobody signed in on.
	ClaudeNotSetUp ClaudeState = "not_set_up"
	// ClaudePreparing is a machine whose environment is not built yet.
	ClaudePreparing ClaudeState = "preparing"
	// ClaudeReady is a login of the chosen contract, as the CLI tells it: only a
	// run shows whether the provider still takes it.
	ClaudeReady ClaudeState = "ready"
	// ClaudeSignedOut is no login any more, or one never finished.
	ClaudeSignedOut ClaudeState = "signed_out"
	// ClaudeOtherContract is a login that may charge another contract.
	ClaudeOtherContract ClaudeState = "other_contract"
	// ClaudeCheckFailed is a CLI that did not say.
	ClaudeCheckFailed ClaudeState = "check_failed"
	// ClaudeRefused is a login the last work here could not use.
	ClaudeRefused ClaudeState = "refused"
	// ClaudeOtherCPU is a machine whose CPU the image that the work needs is not
	// declared for.
	ClaudeOtherCPU ClaudeState = "other_cpu"
)

// Text says the state, and what to do about it, in language.
func (s ClaudeState) Text(language string) string {
	return base.T(language, claudeKeys+"state."+string(s))
}

// ClaudeLogin is how the login stood after the person's last operation on it.
// It tells which machine to start work on; the turn asks the CLI itself.
type ClaudeLogin struct {
	Contract string      `json:"contract"`
	State    ClaudeState `json:"state"`
	// ID names the operation: what a run found of the login before it is past.
	ID string `json:"id"`
	// Disk names what the CLI keeps here, conversations too, until the person
	// deletes it: a conversation goes on only on the disk it began on.
	Disk string `json:"disk"`
}

// ClaudeMachine is how Claude Code stands on a machine the person chose for it;
// "" is one that has not said.
type ClaudeMachine struct {
	ReadUsage bool              `json:"-"`
	Machine   string            `json:"machine"`
	FailedAt  time.Time         `json:"-"`
	Usage     *base.ClaudeUsage `json:"-"`
	State     ClaudeState       `json:"state"`
}

// ClaudeUnready is work of Claude Code that none of the machines chosen takes.
type ClaudeUnready []ClaudeMachine

func (u ClaudeUnready) Error() string { return u.Render("en") }

// Render says of each machine, in language, what to do there.
func (u ClaudeUnready) Render(language string) string {
	lines := []string{base.T(language, claudeKeys+"no_machine")}
	for _, m := range u {
		lines = append(lines, "- "+m.Machine+": "+m.State.Text(language))
	}
	return strings.Join(lines, "\n")
}

func claudeLoginFile(home string) string { return filepath.Join(home, "claude-login.json") }

// ReadClaudeLogin is the login of the contract on the machine of a runtime home.
func ReadClaudeLogin(home, contract string) (ClaudeLogin, error) {
	none := ClaudeLogin{Contract: contract, State: ClaudeNotSetUp}
	file := claudeLoginFile(home)
	data, found, err := base.ReadIfPresent(file)
	if err != nil || !found {
		return none, err
	}
	var login ClaudeLogin
	if err := base.DecodeJSON(data, &login); err != nil {
		return none, base.RecordDecodeError("", file, err)
	}
	if login.Contract != contract {
		return none, nil
	}
	return login, nil
}

// SnapshotRuntime builds and removes snapshots: *vm.Runtime, or a test's
// stand-in.
type SnapshotRuntime interface {
	BuildSnapshot(ctx context.Context, b vm.Build) (string, error)
	RemoveSnapshot(ctx context.Context, path string) error
}

// ClaudeRuntime is the microVM runtime as a login uses it.
type ClaudeRuntime interface {
	SnapshotRuntime
	VolumeKeys(ctx context.Context, prefix string) ([]string, error)
	RemoveDisk(ctx context.Context, name string) error
	Once(ctx context.Context, b vm.Boot, p vm.Process) (vm.Ended, error)
}

// LocalClaude is the official Claude Code on this machine as the person signs
// in to it, on the disk the runs of this machine mount. The person talks to
// the CLI itself: GuildBotics carries the terminal and reads none of it.
type LocalClaude struct {
	// Home is the runtime home, which keeps the disk and the snapshot.
	Home string
	// Package is the Python package the microVM runs.
	Package string
	// Contract is the way to sign in the person chose.
	Contract string
	// Retired is where the Hub of an earlier version kept a login to lend, ""
	// on another machine: deleting takes it too.
	Retired string
	// Nameservers are the device's, where its other environments use them.
	Nameservers []string
	Runtime     ClaudeRuntime
	// Output shows the person what building the environment prints.
	Output func(string)
	Log    *slog.Logger
}

func (c LocalClaude) claude(recipe Recipe) Claude {
	return Claude{Person: ClaudePerson, Contract: c.Contract, Domains: recipe.domains[ClaudeTool]}
}

// keep records what the CLI said of its login.
func (c LocalClaude) keep(state ClaudeState) error {
	login, err := ReadClaudeLogin(c.Home, c.Contract)
	if err != nil {
		return err
	}
	login.State, login.ID = state, rand.Text()
	login.Disk = cmp.Or(login.Disk, rand.Text())
	data, err := json.Marshal(login)
	if err != nil {
		return err
	}
	return base.AtomicWrite(claudeLoginFile(c.Home), data)
}

// Status asks the CLI how its login stands. It neither builds nor signs in.
func (c LocalClaude) Status(ctx context.Context) (ClaudeState, error) {
	unlock, err := c.hold(ctx)
	if err != nil {
		return "", err
	}
	defer unlock()
	if found, err := c.setUp(ctx); err != nil || !found {
		return ClaudeNotSetUp, err
	}
	recipe, err := ClaudeRecipe(filepath.Join(c.Package, "templates"))
	if errors.Is(err, fs.ErrNotExist) {
		return ClaudePreparing, nil
	}
	if err != nil {
		return "", err
	}
	snapshot, err := ReadSnapshotStatus(claudeSnapshots(c.Home), recipe.Name(""))
	if err != nil {
		return "", err
	}
	switch snapshot.State {
	case SnapshotReady:
	case SnapshotFailed:
		_, err := snapshot.Ready()
		return "", err
	default:
		return ClaudePreparing, nil
	}
	state, err := c.run(ctx, recipe, snapshot.Path, "status", nil)
	if err != nil {
		return "", err
	}
	return state, c.keep(state)
}

// setUp is whether the CLI has a disk here for the contract.
func (c LocalClaude) setUp(ctx context.Context) (bool, error) {
	volume, err := c.claude(Recipe{}).volume()
	if err != nil {
		return false, err
	}
	kept, err := c.Runtime.VolumeKeys(ctx, claudeVolumePrefix)
	return slices.Contains(kept, strings.TrimPrefix(volume, claudeVolumePrefix)), err
}

// Login has the person sign in in the CLI's own screens, on terminal, and
// answers how the login stands after it.
func (c LocalClaude) Login(ctx context.Context, terminal Terminal) (ClaudeState, error) {
	return c.attended(ctx, "login", terminal)
}

// Logout has the CLI end its own login, if it keeps anything here.
func (c LocalClaude) Logout(ctx context.Context, terminal Terminal) (ClaudeState, error) {
	if found, err := c.setUp(ctx); err != nil || !found {
		return ClaudeNotSetUp, err
	}
	return c.attended(ctx, "logout", terminal)
}

// Delete removes the disks with everything the CLI kept for the contract, its
// conversations too, once no microVM uses them, and the environment. The
// provider is not told: only the CLI's own logout ends a login there.
func (c LocalClaude) Delete(ctx context.Context) error {
	unlock, err := c.hold(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	volume, err := c.claude(Recipe{}).volume()
	if err != nil {
		return err
	}
	// No work starts here from now on, whatever is left.
	if err := os.Remove(claudeLoginFile(c.Home)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if c.Retired != "" {
		if err := os.RemoveAll(c.Retired); err != nil {
			return err
		}
	}
	kept, err := c.Runtime.VolumeKeys(ctx, volume)
	for _, conversations := range kept {
		if err == nil {
			err = c.Runtime.RemoveDisk(ctx, volume+conversations)
		}
	}
	if err == nil {
		err = os.RemoveAll(filepath.Join(c.Home, "claude-folders", volume))
	}
	if err == nil {
		_, err = RemoveSnapshots(claudeSnapshots(c.Home), func(path string) error { return c.Runtime.RemoveSnapshot(ctx, path) })
	}
	if err != nil && ctx.Err() != nil {
		return stopped()
	}
	return err
}

// stopped is what was cancelled, failed in the CLI or took too long. It is no
// state: the machine can still be signed in.
func stopped() error { return &vm.Failure{Key: claudeKeys + "stopped"} }

// hold keeps a second login of this machine from starting beside this one.
func (c LocalClaude) hold(ctx context.Context) (func(), error) {
	terminal, err := base.TryLock(filepath.Join(c.Home, "claude-terminal.lock"))
	if err != nil {
		return nil, err
	}
	if terminal == nil {
		return nil, &vm.Failure{Key: claudeKeys + "busy"}
	}

	lock, err := waitClaudeLock(ctx, c.Home, "claude-login.lock")
	if err != nil {
		terminal.Release()
		return nil, err
	}
	// Holding the admission gate prevents new work while the last VM drains.
	active, err := waitClaudeLock(ctx, c.Home, "claude-active.lock")
	if err != nil {
		lock.Release()
		terminal.Release()
		return nil, err
	}
	active.Release()
	return func() { lock.Release(); terminal.Release() }, nil
}

func waitClaudeLock(ctx context.Context, home, name string) (*base.FileLock, error) {
	for {
		l, err := base.TryLock(filepath.Join(home, name))
		if err != nil || l != nil {
			return l, err
		}
		select {
		case <-ctx.Done():
			return nil, stopped()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (c LocalClaude) attended(ctx context.Context, action string, terminal Terminal) (state ClaudeState, err error) {
	unlock, err := c.hold(ctx)
	if err != nil {
		return "", err
	}
	defer unlock()
	defer func() {
		if ctx.Err() != nil {
			state, err = "", stopped()
		}
	}()
	recipe, err := ClaudeRecipe(filepath.Join(c.Package, "templates"))
	if err != nil {
		return "", err
	}
	build := ClaudeBuild{Home: c.Home, Nameservers: c.Nameservers, Runtime: c.Runtime, Output: c.Output, Log: c.Log}
	snapshot, err := build.run(ctx, recipe, ClaudeImage{})
	if err != nil {
		return "", err
	}
	if state, err = c.run(ctx, recipe, snapshot, action, terminal); err != nil {
		return "", err
	}
	return state, c.keep(state)
}

// ClaudeImage is an image that work of Claude Code needs its environment on: the
// recipe's own unless it names one.
type ClaudeImage struct{ Reference, Digest string }

// ClaudeBuild builds Claude Code's environment on this machine.
type ClaudeBuild struct {
	// Home is the runtime home, whose snapshots of it these are.
	Home        string
	Nameservers []string
	Runtime     SnapshotRuntime
	Output      func(string)
	Log         *slog.Logger
}

// Prepare has the environment of recipe on images, the recipe's own among them,
// and answers the names of the snapshots that are ready. A build that failed
// waits for its retry, and one that runs elsewhere, as in a sign-in, for the
// next call.
func (c ClaudeBuild) Prepare(ctx context.Context, recipe Recipe, images []ClaudeImage) (ready []string, err error) {
	for _, image := range images {
		name := recipe.Name(image.Digest)
		status, failed := ReadSnapshotStatus(claudeSnapshots(c.Home), name)
		if failed == nil && status.State == SnapshotBuilding {
			continue
		}
		if failed == nil && status.NeedsBuild(time.Now()) {
			_, failed = c.run(ctx, recipe, image)
		} else if failed == nil {
			_, failed = status.Ready()
		}
		if failed == nil {
			ready = append(ready, name)
		}
		err = errors.Join(err, failed)
	}
	return ready, err
}

// Prune removes the environments of an earlier version, and of images no work
// needs any more, once no microVM starts from them.
func (c ClaudeBuild) Prune(ctx context.Context, keep []string) error {
	_, err := PruneSnapshots(claudeSnapshots(c.Home), keep[0], func(name string) bool { return slices.Contains(keep, name) },
		func(path string) (bool, error) { return true, c.Runtime.RemoveSnapshot(ctx, path) })
	return err
}

// ClaudeSnapshot is the snapshot named, told ready before, that a run of Claude
// Code boots.
func ClaudeSnapshot(home, name string) (string, error) {
	return PreparedSnapshot(claudeSnapshots(home), name)
}

// run is the snapshot of recipe on image, built unless it is ready.
func (c ClaudeBuild) run(ctx context.Context, recipe Recipe, image ClaudeImage) (string, error) {
	home, name, resources := claudeSnapshots(c.Home), recipe.Name(image.Digest), config.DefaultResources()
	if path, err := ReadySnapshot(home, name); err == nil {
		return path, nil
	}
	return BuildSnapshot(ctx, home, name, "en", func(ctx context.Context, dir string) (string, error) {
		return c.Runtime.BuildSnapshot(ctx, vm.Build{
			Dir: dir, Steps: recipe.Steps, Name: recipe.Name, Image: cmp.Or(image.Reference, recipe.Image), Digest: image.Digest,
			Pull: image.Reference == "", MemoryMiB: resources.MemoryMiB, CPUs: resources.CPUs, Nameservers: c.Nameservers,
			Home: GuestHome, Output: c.Output, Log: c.Log,
		})
	})
}

// run runs the CLI's action in a microVM of its own, on terminal unless it is
// nil: the CLI's state and its provider are all it has. What the process
// prints ends in the runtime's log, so all it prints is the state.
func (c LocalClaude) run(ctx context.Context, recipe Recipe, snapshot, action string, terminal Terminal) (ClaudeState, error) {
	limit := claudeCheckTimeout
	if terminal != nil {
		limit = claudeLoginTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	b := c.boot(snapshot)
	p := vm.Process{Argv: GuestArgv("guildbotics.guest.claude_login", action, c.Contract), Cwd: GuestHome}
	if err := c.claude(recipe).Apply(&b, &p); err != nil {
		return "", err
	}
	refusal := func() error { return nil }
	if terminal != nil {
		attachment, err := attach(terminal, cancel)
		if err != nil {
			return "", err
		}
		defer attachment.close()
		refusal = attachment.refusal
		b.Network.HostPorts = []uint16{attachment.port}
		if p.Stdin, err = json.Marshal(attachment.request); err != nil {
			return "", err
		}
	}
	ended, err := c.Runtime.Once(ctx, b, p)
	if refused := refusal(); refused != nil {
		return "", refused
	}
	if ctx.Err() != nil {
		return "", stopped()
	}
	if err != nil {
		return "", err
	}
	switch state := ClaudeState(strings.TrimSpace(string(ended.Reply))); state {
	case ClaudeReady, ClaudeSignedOut, ClaudeOtherContract, ClaudeCheckFailed:
		return state, nil
	}
	if terminal != nil {
		// The CLI did not do what the person began, or never told.
		return "", stopped()
	}
	return ClaudeCheckFailed, nil
}

func (c LocalClaude) boot(snapshot string) vm.Boot {
	resources := config.DefaultResources()
	return vm.Boot{
		Snapshot: snapshot, MemoryMiB: resources.MemoryMiB, CPUs: resources.CPUs, Log: c.Log,
		Mounts:  []vm.Mount{{Guest: CodeRoot, Host: c.Package, Readonly: true}},
		Network: vm.Network{Nameservers: c.Nameservers},
	}
}
