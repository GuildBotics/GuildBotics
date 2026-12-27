package hubcli

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/cli"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/runner/ci"
)

// claudeOnHub is Claude Code's own login on the machine of the Hub, on the
// runtime its commands run in.
type claudeOnHub struct{ data string }

func openClaudeOnHub() (cli.ClaudePlace, error) {
	data, err := base.DataDir(os.LookupEnv)
	return claudeOnHub{data}, err
}

func (c claudeOnHub) Choice() (ci.ClaudeChoice, error) {
	choices, err := environment.ReadChoices(c.data, "")
	if err != nil {
		return ci.ClaudeChoice{}, err
	}
	contract, chosen, here := choices.Claude(environment.HubMachine)
	return ci.ClaudeChoice{Contract: contract, Chosen: chosen, Here: here}, nil
}

// Ready is always so: the Hub has the package it hands out.
func (c claudeOnHub) Ready() bool { return true }

func (c claudeOnHub) Local(ctx context.Context, contract string, output func(string)) (environment.LocalClaude, func(), error) {
	home := filepath.Join(c.data, "msb")
	runtime, err := (&microVMs{home: home}).open(ctx)
	if err != nil {
		return environment.LocalClaude{}, nil, err
	}
	return environment.LocalClaude{
		Retired: filepath.Join(c.data, "agent_environment", environment.ClaudeTool), Home: home, Package: base.PythonPackage(), Contract: contract, Nameservers: deviceResolvers(),
		Runtime: runtime, Output: output, Log: slog.Default(),
	}, func() { runtime.Drain(context.WithoutCancel(ctx)) }, nil
}
