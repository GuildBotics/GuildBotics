package commands

import (
	"context"
	"log/slog"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
)

// Placement reserves the machine a prepared run's microVM runs on: the
// Hub's own, or a runner's on another machine. With no placement the Runner
// uses the Hub's own guest.
type Placement interface {
	Place(ctx context.Context, run Placing) (*Placed, error)
}

// Placing is a run to place: its command, the Hub's device and its own
// guest. Interrupted fires when the server stops for the run to resume
// later: a run still waiting for a machine leaves the queue.
type Placing struct {
	Command     environment.Command
	Host        environment.Host
	Guest       environment.Guest
	Interrupted <-chan struct{}
	Log         *slog.Logger
	Waiting     func(bool)
	// HubOnly is a run no other machine may hold.
	HubOnly bool
	// Uses are what the run does with its AI CLI tools.
	Uses []string
}

// HubRunner names the Hub machine even without an attached code host.
const HubRunner = "hub-runner"

// Placed is where a run was placed: the guest its entry runs in, the
// runner and slot of the checkout it works in (Slot "" when it keeps none
// of a runner's), and its reservation, which Release gives back.
type Placed struct {
	Resources    config.Resources
	Guest        environment.Guest
	Runner, Slot string
	KeepCheckout bool
	Release      func()
	// Checkpoint saves a tool's session the run's microVM on another
	// machine holds, then calls persist; nil on the Hub's machine.
	Checkpoint Checkpoint
	// LoginRefused keeps such work off the machine whose own login of the tool
	// could not be used; nil for a tool whose login the Hub lends.
	LoginRefused func()
	// ClaudeDisk names the disk of Claude Code's login there, which keeps its
	// conversations.
	ClaudeDisk string
}

// Checkpoint saves session id of tool, which a runner's microVM holds, on
// the Hub, then calls persist, whose result it answers. It answers nil when
// the runner had nothing to save yet.
type Checkpoint func(ctx context.Context, tool, id string, persist func() (any, error)) (any, error)

// PlacementFailure is a run no machine took, or may take, or whose machine
// went away:
// its code and error type, and what the person is told in a language;
// Deferred work other than a manual run waits for its next run.
type PlacementFailure struct {
	Code, ErrorType string
	Say             func(language string) string
	Deferred        bool
}

func (f *PlacementFailure) Error() string { return f.Say("en") }

// The codes of the placement failures the work that asked reacts to: the
// run's runner went away, no machine is large enough for it, or the person
// does not allow its AI CLI tool.
const (
	RunnerInterrupted = "member_runner_interrupted"
	RunnerCapacity    = "member_runner_capacity"
	ToolNotAllowed    = "cli_tool_not_allowed"
)

// CallRefused is a host call a checkpoint refused, for the reason
// app_api.errors.<Key> says.
type CallRefused struct{ Key string }

func (c CallRefused) Error() string { return base.T("en", "app_api.errors."+c.Key) }

// Said is a failure's sentence: key with params in the language asked.
func Said(key string, params ...string) func(string) string {
	return func(language string) string { return base.T(language, key, params...) }
}
