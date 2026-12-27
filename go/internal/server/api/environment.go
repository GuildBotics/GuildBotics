package api

import (
	"context"
	"errors"
	"net/http"
	"slices"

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

// selectTool replaces what the person chose of an AI CLI tool after reading
// its terms (PUT /intelligences/cli-agents/{agent}/selection). Choosing starts
// nothing: the environment the choice asks for is built as any other change.
func (a *API) selectTool(w http.ResponseWriter, r *http.Request) {
	tool, found := toollogin.Find(r.PathValue("agent"))
	if !found || a.toolLogin == nil {
		fail(w, r, http.StatusUnprocessableEntity, "validation_error", nil)
		return
	}
	var request environment.ChoiceRequest
	if !decode(w, r, &request) {
		return
	}
	switch err := a.toolLogin.Choose(tool, request); {
	case errors.Is(err, environment.ErrTermsChanged):
		fail(w, r, http.StatusConflict, "cli_tool_terms_changed", nil)
	case err != nil:
		if _, refused := errors.AsType[*environment.NotAllowed](err); !refused {
			refuse(w, r, commands.Defect(a.log, err, "OSError"))
			return
		}
		refuse(w, r, &commands.Refusal{Status: http.StatusUnprocessableEntity, Code: commands.ToolNotAllowed, Reason: environment.Spoken(err, language(r))})
	default:
		reply(w, http.StatusOK, struct{}{})
	}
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
	Selection        environment.ChoiceView  `json:"selection"`
}

func (a *API) environmentTools(members []env.Member, lang string) []environmentTool {
	result := []environmentTool{}
	if a.toolLogin == nil {
		return result
	}
	choices, unreadable := a.toolLogin.Choices()
	tools, _ := toollogin.Catalog()
	for _, tool := range tools {
		status := a.toolLogin.Status(tool)
		uses := []string{"own"}
		if slices.ContainsFunc(members, func(member env.Member) bool {
			return member.Scheduled && slices.ContainsFunc(member.Slots, func(slot env.Slot) bool { return slot.Tool == tool.Name })
		}) {
			uses = append(uses, "scheduled")
		}
		row := environmentTool{Status: status, Label: tool.Label, ConfigReference: "cli_agents/" + tool.Name + "/default.yml",
			CredentialsSaved: status.Saved, Problem: a.toolLogin.DisplayProblem(tool, status, lang, uses...),
			UsageSupported: tool.Name == "codex" || tool.Name == "claude" || tool.Name == "grok",
			Members:        []environmentToolMember{}}
		row.Terms, _ = tool.Terms(a.toolLogin.Package, lang)
		if unreadable == nil {
			row.Selection = choices.View(tool.Name)
		}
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
