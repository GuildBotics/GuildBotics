package client

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/protocol/memberrun"
	"guildbotics/go/internal/runner"
	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/vm"
)

// claudeChoiceFile keeps, among the worker's files, what the Hub last said the
// person chose for Claude Code: they sign in on this machine without a
// credential for the Hub.
const claudeChoiceFile = "claude-choice.json"

// keepClaudeChoice keeps choice; nil is a Hub that could not read it, which
// changes nothing.
func keepClaudeChoice(root string, choice *ci.ClaudeChoice) error {
	if choice == nil {
		return nil
	}
	data, err := json.Marshal(choice)
	if err != nil {
		return err
	}
	file := filepath.Join(root, claudeChoiceFile)
	if held, found, err := base.ReadIfPresent(file); err != nil || found && string(held) == string(data) {
		return err
	}
	return base.AtomicWrite(file, data)
}

// heldClaudeChoice is the choice kept in root.
func heldClaudeChoice(root string) (ci.ClaudeChoice, error) {
	var choice ci.ClaudeChoice
	data, found, err := base.ReadIfPresent(filepath.Join(root, claudeChoiceFile))
	if err == nil && found {
		err = base.DecodeJSON(data, &choice)
	}
	return choice, err
}

// claudeLogin is how Claude Code's login stands here, for the Hub to know
// whether to give this machine such work; nil unless the person chose it.
func (w *Worker) claudeLogin() *ci.ClaudeLogin {
	choice, err := heldClaudeChoice(w.root)
	if err != nil || !choice.Here {
		return nil
	}
	login, err := environment.ReadClaudeLogin(w.vmHome, choice.Contract)
	if err != nil {
		w.log.Warn("cannot read the state of the Claude Code login: " + err.Error())
		login.State = environment.ClaudeCheckFailed
	}
	if login.State == environment.ClaudeReady && !w.claudeBuilt() {
		login.State = environment.ClaudePreparing
	}
	usage, failed := environment.ClaudeReading(w.vmHome, login)
	return &ci.ClaudeLogin{Usage: usage, UsageFailedAt: failed, Contract: choice.Contract, State: string(login.State), ID: login.ID, Disk: login.Disk}
}

// claudeBuilt is whether the environment of Claude Code is one of the snapshots
// told ready; w.mu is held.
func (w *Worker) claudeBuilt() bool {
	recipe, err := environment.ClaudeRecipe(filepath.Join(packageAt(w.root), "templates"))
	return err == nil && slices.Contains(w.state.snapshots, recipe.Name(""))
}

// prepareClaude has the environment of Claude Code on images, and answers the
// snapshots of it that are ready.
func (w *Worker) prepareClaude(ctx context.Context, templates string, images []environment.ClaudeImage) ([]string, error) {
	recipe, err := environment.ClaudeRecipe(templates)
	if err != nil {
		return nil, err
	}
	// A build that runs is on its way, whatever failed before.
	build := environment.ClaudeBuild{Home: w.vmHome, Runtime: w.runtime, Output: func(string) { w.setPreparing() }, Log: w.log}
	names, err := build.Prepare(ctx, recipe, images)
	// Keep the default snapshot while its image cannot be used.
	if err != nil || len(names) < len(images) || images[0].Digest != "" || !w.active.TryLock() {
		return names, err
	}
	defer w.active.Unlock()
	w.mu.Lock()
	keep := slices.Concat(names, w.state.snapshots)
	w.mu.Unlock()
	if err := build.Prune(ctx, keep); err != nil {
		w.log.Warn("cannot prune the environments of Claude Code: " + err.Error())
	}
	return names, nil
}

// booted is the snapshot plan boots here, and Claude Code when it runs that:
// only while the person allows it on this machine, on the contract they chose.
func (w *Worker) booted(plan memberrun.Plan) (string, *environment.Claude, error) {
	if plan.Claude == nil {
		snapshot, err := environment.PreparedSnapshot(w.vmHome, plan.Snapshot)
		return snapshot, nil, err
	}
	choice, err := heldClaudeChoice(w.root)
	if err != nil {
		return "", nil, err
	}
	if !choice.Here || choice.Contract != plan.Claude.Contract {
		return "", nil, &vm.Failure{Key: "intelligences.agent_environment.claude.not_chosen"}
	}
	snapshot, err := environment.ClaudeSnapshot(w.vmHome, plan.Snapshot)
	if err != nil {
		return "", nil, err
	}
	claude, err := environment.NewClaude(filepath.Join(packageAt(w.root), "templates"), plan.Claude.Contract, plan.Claude.Conversations)
	if err == nil {
		claude.Slots, claude.LogicalCPUs, claude.ReadOnly = plan.Slots, plan.LogicalCPUs, plan.ReadOnly
	}
	return snapshot, claude, err
}

// ClaudeHere is Claude Code's own login on this machine, in the storage its
// runner has and no other user's.
type ClaudeHere struct {
	m    Machine
	root string
}

// forgetClaudeChoice drops the choice of a machine that runs nothing any more.
func forgetClaudeChoice(ctx context.Context, m Machine) {
	if here, err := OpenClaudeHere(ctx, m); err == nil {
		_ = os.Remove(filepath.Join(here.worker(), claudeChoiceFile))
	}
}

// OpenClaudeHere finds the runner's storage. It is refused to anyone but the
// user it belongs to.
func OpenClaudeHere(ctx context.Context, m Machine) (*ClaudeHere, error) {
	language := language(ctx, m.Env.Lookup)
	machineRoot, err := machineRoot(m.Env)
	if err != nil {
		return nil, err
	}
	protected, err := protectedMachineRoot(language)
	if err != nil {
		return nil, err
	}
	if protected != "" {
		machineRoot = protected
	} else if command := protectedCommand(); command != "" {
		// Another storage, which this command is not the one to open.
		return nil, errors.New(base.T(language, "intelligences.agent_environment.claude.protected", "command", command))
	}
	root := filepath.Join(machineRoot, "runner")
	if _, err := os.Stat(root); errors.Is(err, os.ErrNotExist) {
		return nil, errors.New(base.T(language, "cli.server.runner_join_required"))
	}
	config, err := ci.Load("", root)
	if err != nil {
		return nil, ci.RunnerError(err, language)
	}
	root = config.Runner.Root(root)
	if protected != "" {
		if err := secureWindowsStorage(root, language); err != nil {
			return nil, err
		}
	}
	if err := ProtectRunnerStorage(root, machineRoot, language, "msb-home", "runtime", "member-runs"); err != nil {
		return nil, err
	}
	return &ClaudeHere{m, root}, nil
}

func (c *ClaudeHere) worker() string { return filepath.Join(c.root, "member-runs") }

// Choice is what the person chose, as the runner last heard it.
func (c *ClaudeHere) Choice() (ci.ClaudeChoice, error) { return heldClaudeChoice(c.worker()) }

// Ready is whether the runner has what the environment is made of.
func (c *ClaudeHere) Ready() bool { return packaged(c.worker()) }

// Local is the login on the microVM runtime of the runner; drain waits for a
// microVM still booting once a login was given up.
func (c *ClaudeHere) Local(ctx context.Context, contract string, output func(string)) (local environment.LocalClaude, drain func(), err error) {
	language := language(ctx, c.m.Env.Lookup)
	files, err := c.m.target().prepareRuntime(ctx, filepath.Join(c.root, "runtime"), language, c.m.Transport)
	if err != nil {
		return local, nil, err
	}
	home := filepath.Join(c.root, "msb-home")
	opened, err := vm.OpenBuilder(ctx, home, files, c.m.Env.Lookup)
	if err != nil {
		return local, nil, err
	}
	return environment.LocalClaude{
		Home: home, Package: packageAt(c.worker()), Contract: contract, Runtime: opened, Output: output, Log: slog.Default(),
	}, func() { opened.Drain(context.WithoutCancel(ctx)) }, nil
}

// learnClaudeChoice keeps the choice before the runner's first request for it:
// the person is asked as the join ends.
func learnClaudeChoice(ctx context.Context, m Machine, origin, token string) error {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	resp, err := memberGet(ctx, runner.NewAPI(origin, token, m.Transport), "preparation")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	var status ci.MemberPreparation
	if err := base.DecodeJSON(data, &status); err != nil {
		return err
	}
	here, err := OpenClaudeHere(ctx, m)
	if err != nil {
		return err
	}
	return keepClaudeChoice(here.worker(), status.Claude)
}
