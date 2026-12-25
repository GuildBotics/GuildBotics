package commands

import (
	"context"

	"guildbotics/go/internal/config"
	"guildbotics/go/internal/protocol"
)

// guard refuses a run of a command file the screen selected unless that
// file, at the revision the screen read, is the one the run would run, and
// it may run.
func (r *Runner) guard(s Setting, roots config.CommandRoots, team config.Team, request protocol.RunRequest, person, language string) *Refusal {
	id := *request.ExpectedCommandFileID
	selected, err := roots.SelectedFile(id, team.Language)
	if err != nil {
		return Defect(s.Log, err, "OSError")
	}
	if selected == "" {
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
