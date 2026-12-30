package commands

import (
	"context"
	"path/filepath"
	"slices"

	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/server/ops/toollogin"
	"guildbotics/go/internal/vm"
)

// ToolsAllowed is why the member person's command name with args does not
// start: an AI CLI tool it needs is not allowed, or device, unless nil, has no
// environment with it yet. A command that cannot be read is the run's to report.
func (r *Runner) ToolsAllowed(s Setting, device *environment.Device, person, name string, args ...string) error {
	configDir := filepath.Join(s.Workspace, ".guildbotics", "config")
	team, err := config.LoadScheduledTeam(configDir, s.IdentityRoot, s.LastParticipation)
	if err != nil {
		return nil
	}
	roots := config.CommandRoots{Config: configDir, Templates: filepath.Join(r.Package, "templates")}
	path, err := roots.Resolve(name, team.Language, person)
	if err != nil {
		return nil
	}
	tools, err := r.allowedTools(roots, path, team.Language, person, args)
	if err == nil && device != nil {
		err = device.Elsewhere(tools)
	}
	return err
}

// allowedTools are the AI CLI tools the command at path says it needs for
// args, all allowed; or why one of them is not.
func (r *Runner) allowedTools(roots config.CommandRoots, path, language, person string, args []string) ([]string, error) {
	if r.ToolLogin == nil {
		return nil, nil
	}
	var tools []string
	for _, need := range roots.Needs(path, language, person, args...) {
		if need.Kind != "cli_agent" {
			continue
		}
		name := need.Tool
		if name == "" {
			// A command that only says it uses an AI CLI runs the member's.
			name, _, _ = config.BrainTool(roots, person, "agent")
		}
		if tool, found := toollogin.Find(name); found {
			if err := r.ToolLogin.Allowed("", tool); err != nil {
				return nil, err
			}
			tools = append(tools, name)
		}
	}
	if slices.Contains(tools, environment.ClaudeTool) && slices.ContainsFunc(tools, func(tool string) bool { return tool != environment.ClaudeTool }) {
		return nil, errClaudeAlone
	}
	return tools, nil
}

// errClaudeAlone is work of Claude Code together with another AI CLI tool: no
// other tool runs where its login is.
var errClaudeAlone = &vm.Failure{Key: "intelligences.agent_environment.claude.alone"}

// claude is Claude Code as the command c runs it: on the contract the person
// chose, with the member's conversations in the workspace.
func (r *Runner) claude(c environment.Command) (*environment.Claude, error) {
	choices, err := r.ToolLogin.Choices()
	if err != nil {
		return nil, err
	}
	contract, _, _ := choices.Claude("")
	conversations := ""
	if !c.Access.ReadOnly {
		conversations = environment.VolumeKey(c.Workspace + "\x00" + c.PersonID)
	}
	return environment.NewClaude(filepath.Join(r.Package, "templates"), contract, conversations)
}

// notAllowed is a run that does not start because of err, as ToolsAllowed
// answers it.
func notAllowed(err error) *PlacementFailure {
	return &PlacementFailure{Code: ToolNotAllowed, ErrorType: "CommandError",
		Say: func(language string) string { return environment.Spoken(err, language) }}
}

// ToolRefusal answers a request for a run that does not start because of err.
func ToolRefusal(err error, language string) *Refusal {
	refusal := commandError(environment.Spoken(err, language), nil)
	refusal.FailureCategory = ToolNotAllowed
	return refusal
}

// ReadClaudeUsage rechecks the choice before opening the local runtime.
func (s *Runner) ReadClaudeUsage(ctx context.Context) {
	choices, err := environment.ReadChoices(s.ToolLogin.Data, s.Package)
	if err != nil {
		return
	}
	contract, _, here := choices.Claude(environment.HubMachine)
	if !here || !choices.ReadsClaudeUsage(environment.HubMachine) {
		return
	}
	local := environment.LocalClaude{Home: filepath.Join(s.ToolLogin.Data, "msb"), Package: s.Package, Contract: contract}
	if s.Resolvers != nil {
		local.Nameservers = s.Resolvers()
	}
	if guest, err := s.Guest(ctx); err == nil {
		if g, ok := guest.(environment.MicroVM); ok {
			local.Runtime, _ = g.Runtime.(environment.ClaudeRuntime)
			local.Log = g.Log
		}
	}
	local.ReadUsage(ctx)
}
