package commands

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"unicode/utf8"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/server/ops/toollogin"
	"guildbotics/go/internal/setup"
)

// What the command screens offer and whether a selected file can run, as
// the Python version answers them (app_api/command_catalog.py). What a
// command needs is met as this device and the project can provide it, read
// once per answer.

// LoadTeam is the team of the configuration configDir, or why it cannot be
// read: a member's broken file is the person's to fix.
func LoadTeam(log *slog.Logger, configDir, identityRoot string) (config.Team, *Refusal) {
	return loadTeam(log, configDir, identityRoot, nil)
}

func loadTeam(log *slog.Logger, configDir, identityRoot string, previous config.LastParticipation) (config.Team, *Refusal) {
	team, err := config.LoadScheduledTeam(configDir, identityRoot, previous)
	if err == nil {
		return team, nil
	}
	if base.IsManagedLink(err) {
		return config.Team{}, PathRefusal(400, "member_config_invalid", err)
	}
	if file, ok := errors.AsType[*config.FileError](err); ok {
		return config.Team{}, &Refusal{Status: 400, Code: "member_config_invalid", Reason: file.Error(), Context: map[string]any{"path": file.Path}}
	}
	return config.Team{}, Defect(log, err, "ValueError")
}

// Requirement is one kind of what a command needs, and whether this device
// and the project meet it, with the first reason they do not.
type Requirement struct {
	Kind      string `json:"kind"`
	Satisfied bool   `json:"satisfied"`
	Message   string `json:"message"`
}

// Facts are what this device and the project provide that commands need,
// read once.
type Facts struct {
	// environment is why no command can run on this device; "" when one can.
	environment string
	// tools are why each AI CLI tool cannot start a turn; "" for one that can.
	tools map[string]string
	// services are the names of the project's services, by kind.
	services map[string]bool
	// llm is whether a model provider's API key is set, and llmProblem why
	// that cannot be told.
	llm        bool
	llmProblem string
}

// Facts reads what this device and the workspace of s provide, its
// sentences in language.
func (r *Runner) Facts(ctx context.Context, s Setting, language string) *Facts {
	f := &Facts{tools: map[string]string{}, services: map[string]bool{}}
	device, err := r.Available(ctx, s)
	if err != nil {
		f.environment = environment.Spoken(err, language)
	}
	if tools, err := toollogin.Catalog(); err == nil && r.ToolLogin != nil {
		for _, tool := range tools {
			f.tools[tool.Name] = r.ToolLogin.Refusal(tool, language)
			if f.environment == "" && f.tools[tool.Name] == "" {
				f.tools[tool.Name] = environment.Spoken(device.Elsewhere([]string{tool.Name}), language)
			}
		}
	}
	configDir := filepath.Join(s.Workspace, ".guildbotics", "config")
	if project, err := config.ReadProject(configDir); err == nil {
		for kind, service := range mapping(project["services"]) {
			// A name that is there is a service, as str(name) reads it.
			name, named := mapping(service)["name"]
			f.services[kind] = named && name != ""
		}
	}
	keys, err := setup.ProviderEnvKeys(filepath.Join(r.PackageDir(), "templates"), configDir)
	f.llmProblem = environment.Spoken(err, language)
	for _, name := range slices.Sorted(maps.Values(keys)) {
		if _, found, err := r.hostSecret(s, r.Keychain, name); err == nil && found {
			f.llm = true
			break
		}
	}
	return f
}

func mapping(value any) map[string]any {
	m, _ := value.(map[string]any)
	return m
}

// PackageDir is the Python package the runs use.
func (r *Runner) PackageDir() string {
	if r.Package != "" {
		return r.Package
	}
	return base.PythonPackage()
}

// unmet is why the need kind (with tool) is not met; false when it is.
func (f *Facts) unmet(kind, tool string) (string, bool) {
	switch kind {
	case "environment":
		return f.environment, f.environment != ""
	case "cli_agent":
		// A tool the catalog does not know cannot start a turn either.
		if tool == "" {
			return "", false
		}
		reason, known := f.tools[tool]
		return reason, !known || reason != ""
	case "code_hosting_service", "ticket_service", "chat_service":
		return "", !f.services[kind]
	case "llm":
		return f.llmProblem, !f.llm
	}
	return "", false
}

// Requirements are needs by kind: met when all of its needs are, with the
// first reason one is not.
func (f *Facts) Requirements(needs []config.Need) []Requirement {
	requirements := []Requirement{}
	for _, need := range needs {
		i := slices.IndexFunc(requirements, func(r Requirement) bool { return r.Kind == need.Kind })
		if i < 0 {
			requirements = append(requirements, Requirement{Kind: need.Kind, Satisfied: true})
			i = len(requirements) - 1
		}
		if reason, unmet := f.unmet(need.Kind, need.Tool); unmet {
			requirements[i].Satisfied = false
			if requirements[i].Message == "" {
				requirements[i].Message = reason
			}
		}
	}
	return requirements
}

// Blocked is why a selected file cannot run as the screen read it: its
// code and what the screen reads beside it.
type Blocked struct {
	Code    string
	Context map[string]any
}

// Evaluate is why the shared file path, as the revision expected the
// screen read, is not what command runs for person ("" for none) in the
// workspace of s, whose team and command roots these are, and what it
// needs, said in language. A blocked file's needs are not read. The checks
// go in turn: the revision (command_file_changed, with current_revision),
// the file the name runs (command_file_shadowed, with shadow_source), the
// source (command_file_invalid_source and the other codes of
// config.ValidateSource, with its context and message), and the needs
// (command_requirement_missing, when one is not met). A run evaluates it in
// its copy of the configuration, which is what it then runs.
func (r *Runner) Evaluate(ctx context.Context, s Setting, roots config.CommandRoots, team config.Team,
	path, expected, command, person, language string) (*Blocked, []Requirement, error) {
	data, err := roots.Read(path)
	if err != nil {
		return nil, nil, err
	}
	if current := config.CommandFileRevision(data); current != expected {
		return &Blocked{"command_file_changed", map[string]any{"current_revision": current}}, []Requirement{}, nil
	}
	runs, err := roots.Resolve(command, team.Language, person)
	if base.IsManagedLink(err) {
		return nil, nil, err
	}
	if err != nil {
		runs = ""
	}
	if runs == "" || filepath.Clean(runs) != filepath.Clean(path) {
		return &Blocked{"command_file_shadowed", map[string]any{"shadow_source": roots.ShadowSource(runs)}}, []Requirement{}, nil
	}
	invalid := config.InvalidUTF8()
	if utf8.Valid(data) {
		invalid = config.ValidateSource(filepath.Ext(path), string(data))
	}
	if invalid != nil {
		context := maps.Clone(invalid.Context)
		context["message"] = invalid.Message
		return &Blocked{invalid.Code, context}, []Requirement{}, nil
	}
	requirements := r.Facts(ctx, s, language).Requirements(roots.Needs(path, team.Language, person))
	if slices.ContainsFunc(requirements, func(r Requirement) bool { return !r.Satisfied }) {
		return &Blocked{"command_requirement_missing", map[string]any{}}, requirements, nil
	}
	return nil, requirements, nil
}
