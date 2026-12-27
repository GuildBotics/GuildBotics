package environment

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"log/slog"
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
)

// Text says the state, and what to do about it, in language.
func (s ClaudeState) Text(language string) string {
	return base.T(language, claudeKeys+"state."+string(s))
}

// ClaudeRuntime is the microVM runtime as a login uses it: *vm.Runtime, or a
// test's stand-in.
type ClaudeRuntime interface {
	VolumeKeys(ctx context.Context, prefix string) ([]string, error)
	RemoveDisk(ctx context.Context, name string) error
	BuildSnapshot(ctx context.Context, b vm.Build) (string, error)
	RemoveSnapshot(ctx context.Context, path string) error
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
	// Nameservers are the device's, where its other environments use them.
	Nameservers []string
	Runtime     ClaudeRuntime
	// Output shows the person what building the environment prints.
	Output func(string)
	Log    *slog.Logger
}

func (c LocalClaude) claude(recipe Recipe) Claude {
	return Claude{Person: ClaudePerson, Contract: c.Contract, Domains: recipe.domains[claudeTool]}
}

// Status asks the CLI how its login stands. It neither builds nor signs in.
func (c LocalClaude) Status(ctx context.Context) (ClaudeState, error) {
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
	return c.run(ctx, recipe, snapshot.Path, "status", nil)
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

// Delete removes the disk with everything the CLI kept for the contract, once
// no microVM uses it, and the environment. The provider is not told: only the
// CLI's own logout ends a login there.
func (c LocalClaude) Delete(ctx context.Context) error {
	lock, err := c.hold()
	if err != nil {
		return err
	}
	defer lock.Release()
	volume, err := c.claude(Recipe{}).volume()
	if err != nil {
		return err
	}
	if err = c.Runtime.RemoveDisk(ctx, volume); err == nil {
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
func (c LocalClaude) hold() (*base.FileLock, error) {
	lock, err := base.TryLock(filepath.Join(c.Home, "claude-login.lock"))
	if err == nil && lock == nil {
		err = &vm.Failure{Key: claudeKeys + "busy"}
	}
	return lock, err
}

func (c LocalClaude) attended(ctx context.Context, action string, terminal Terminal) (state ClaudeState, err error) {
	lock, err := c.hold()
	if err != nil {
		return "", err
	}
	defer lock.Release()
	defer func() {
		if ctx.Err() != nil {
			state, err = "", stopped()
		}
	}()
	recipe, err := ClaudeRecipe(filepath.Join(c.Package, "templates"))
	if err != nil {
		return "", err
	}
	snapshot, err := c.build(ctx, recipe)
	if err != nil {
		return "", err
	}
	return c.run(ctx, recipe, snapshot, action, terminal)
}

// build is the snapshot of recipe, built unless it is ready.
func (c LocalClaude) build(ctx context.Context, recipe Recipe) (string, error) {
	home, name, resources := claudeSnapshots(c.Home), recipe.Name(""), config.DefaultResources()
	if path, err := ReadySnapshot(home, name); err == nil {
		return path, nil
	}
	path, err := BuildSnapshot(ctx, home, name, "en", func(ctx context.Context, dir string) (string, error) {
		return c.Runtime.BuildSnapshot(ctx, vm.Build{
			Dir: dir, Steps: recipe.Steps, Name: recipe.Name, Image: recipe.Image, Pull: true,
			MemoryMiB: resources.MemoryMiB, CPUs: resources.CPUs, Nameservers: c.Nameservers,
			Home: GuestHome, Output: c.Output, Log: c.Log,
		})
	})
	if err != nil {
		return "", err
	}
	// One of an earlier version.
	if _, err := PruneSnapshots(home, name, nil, func(path string) (bool, error) {
		return true, c.Runtime.RemoveSnapshot(ctx, path)
	}); err != nil {
		c.Log.Warn("cannot prune Claude Code's snapshots", "error", err)
	}
	return path, nil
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
	resources := config.DefaultResources()
	b := vm.Boot{
		Snapshot: snapshot, MemoryMiB: resources.MemoryMiB, CPUs: resources.CPUs, Log: c.Log,
		Mounts:  []vm.Mount{{Guest: CodeRoot, Host: c.Package, Readonly: true}},
		Network: vm.Network{Nameservers: c.Nameservers},
	}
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
