package api

import (
	"context"
	"net/http"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/server/ops/commands"
	env "guildbotics/go/internal/server/ops/environment"
	"guildbotics/go/internal/server/ops/toollogin"
)

// environmentStatus answers the selected workspace's preflight
// (GET /intelligences/agent-environment).
func (a *API) environmentStatus(w http.ResponseWriter, r *http.Request) {
	workspace, resolved := a.requestedWorkspace(w, r)
	if !resolved {
		return
	}
	if workspace == "" {
		fail(w, r, http.StatusBadRequest, "config_not_found", nil)
		return
	}
	status, err := a.environment.Status(r.Context(), workspace, language(r))
	if err != nil {
		refuse(w, r, &commands.Refusal{Status: http.StatusInternalServerError, Code: "internal_error", Reason: err.Error()})
		return
	}
	reply(w, http.StatusOK, struct {
		env.Status
		Tools []environmentTool `json:"tools"`
	}{status, a.environmentTools(status.Members, language(r))})
}

// environmentImages answers the images the runtime holds for the picker
// (GET /intelligences/agent-environment/images).
func (a *API) environmentImages(w http.ResponseWriter, r *http.Request) {
	root, ok := a.requestedWorkspace(w, r)
	if ok {
		reply(w, http.StatusOK, a.environment.Images(r.Context(), root, language(r)))
	}
}

// buildEnvironment starts building the selected workspace's snapshot as the
// server's work, which a forced stop cancels
// (POST /intelligences/agent-environment/build).
func (a *API) buildEnvironment(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Force bool `json:"force,omitzero"`
	}
	if !decode(w, r, &input) {
		return
	}
	workspace, resolved := a.requestedWorkspace(w, r)
	if !resolved {
		return
	}
	if workspace == "" {
		fail(w, r, http.StatusBadRequest, "config_not_found", nil)
		return
	}
	lang := language(r)
	release, ok := a.Admit()
	if !ok {
		fail(w, r, 409, "command_workspace_changing", nil)
		return
	}
	a.environment.BeginBuild(workspace)
	if !a.Work.Go(func(ctx context.Context) {
		defer release()
		a.environment.RunBuild(ctx, workspace, lang, func(ctx context.Context, onLine func(string)) error {
			return a.environment.Build(ctx, workspace, input.Force, lang, onLine)
		})
	}) {
		release()
		fail(w, r, http.StatusServiceUnavailable, "server_stopping", nil)
		return
	}
	reply(w, http.StatusOK, map[string]any{"state": "building", "output": []string{}})
}

type environmentToolMember struct {
	PersonID string `json:"person_id"`
	Name     string `json:"name"`
	Slot     string `json:"slot"`
}

type environmentTool struct {
	toollogin.Status
	Label            string                  `json:"label"`
	ConfigReference  string                  `json:"config_reference"`
	CredentialsSaved bool                    `json:"credentials_saved"`
	Problem          string                  `json:"problem"`
	UsageSupported   bool                    `json:"usage_supported"`
	UsageCheck       any                     `json:"usage_check"`
	Members          []environmentToolMember `json:"members"`
	Terms            *environment.Terms      `json:"terms"`
}

func (a *API) environmentTools(members []env.Member, lang string) []environmentTool {
	result := []environmentTool{}
	if a.toolLogin == nil {
		return result
	}
	tools, _ := toollogin.Catalog()
	for _, tool := range tools {
		status := a.toolLogin.Status(tool)
		row := environmentTool{Status: status, Label: tool.Label, ConfigReference: "cli_agents/" + tool.Name + "/default.yml",
			CredentialsSaved: status.Saved, Problem: a.toolLogin.DisplayProblem(tool, status, lang),
			UsageSupported: tool.Name == "codex" || tool.Name == "claude" || tool.Name == "grok",
			Members:        []environmentToolMember{}}
		row.Terms, _ = tool.Terms(lang)
		if status.Saved {
			probe := a.probe(tool.Name)
			probe.mu.Lock()
			check := probe.check
			probe.mu.Unlock()
			if check != nil {
				row.UsageCheck = check
			}
			if row.Problem == "" && check["status"] == "failed" {
				row.Problem = base.T(lang, "app_api.errors.cli_agent_usage_failed", "label", tool.Label)
			}
		}
		for _, member := range members {
			for _, slot := range member.Slots {
				if slot.Tool == tool.Name {
					row.Members = append(row.Members, environmentToolMember{member.PersonID, member.Name, slot.Slot})
				}
			}
		}
		result = append(result, row)
	}
	return result
}
