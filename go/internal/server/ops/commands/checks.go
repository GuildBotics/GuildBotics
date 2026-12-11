package commands

import (
	"context"
	"path/filepath"
	"slices"

	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/workspace"
)

// clientName refuses a client's directory the run's member may not work
// in, compared by name only: the directory may not exist on this machine.
func (r *Runner) clientName(s Setting, cwd, person string, readOnly bool) *Refusal {
	registered, err := workspace.Registered(s.Data)
	if err != nil {
		return Defect(s.Log, err, "OSError")
	}
	resolved, err := environment.Resolve(environment.Exposure{Workspace: s.Workspace, Home: r.Home, Registered: registered, ReadOnly: readOnly})
	if err != nil {
		return Defect(s.Log, err, "OSError")
	}
	if environment.ManagedClone(s.Workspace, person, cwd) {
		own := filepath.Join(s.Workspace, ".guildbotics")
		resolved.Denied = slices.DeleteFunc(resolved.Denied, func(p string) bool { return p == own })
	}
	if environment.ValidateClientName(cwd, resolved, readOnly) != nil {
		return &Refusal{Status: 400, Code: "command_error", Key: "app_api.errors.command_client_cwd_refused"}
	}
	return nil
}

// guard refuses a run of a command file the screen selected unless that
// file, at the revision the screen read, is the one the run would run, and
// it may run.
func (r *Runner) guard(s Setting, roots config.CommandRoots, team config.Team, request protocol.RunRequest, person, language string) *Refusal {
	id := *request.ExpectedCommandFileID
	selected, ok := roots.SelectedFile(id, team.Language)
	if !ok {
		return &Refusal{Status: 404, Code: "command_file_not_found", Key: "app_api.errors.command_file_not_found.unknown",
			Params: []string{"file_id", id}}
	}
	blocked, _, err := r.Evaluate(context.Background(), s, roots, team, selected, *request.ExpectedCommandFileRevision,
		request.Command, person, language)
	if err != nil {
		return Defect(s.Log, err, "OSError")
	}
	if blocked != nil {
		return &Refusal{Status: 409, Code: blocked.Code, Key: "app_api.errors.command_not_runtime_target", Context: blocked.Context}
	}
	return nil
}
