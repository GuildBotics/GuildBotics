package api

import (
	"context"
	"net/http"

	"guildbotics/go/internal/server/ops/commands"
	"guildbotics/go/internal/server/ops/toollogin"
)

// environmentStatus answers the selected workspace's preflight
// (GET /intelligences/agent-environment).
func (a *API) environmentStatus(w http.ResponseWriter, r *http.Request) {
	workspace := a.Selected().Workspace
	if workspace == "" {
		fail(w, r, http.StatusBadRequest, "config_not_found", nil)
		return
	}
	status, err := a.environment.Status(r.Context(), workspace, language(r))
	if err != nil {
		refuse(w, r, &commands.Refusal{Status: http.StatusInternalServerError, Code: "internal_error", Reason: err.Error()})
		return
	}
	tools, err := toollogin.Catalog()
	if err != nil {
		fail(w, r, http.StatusInternalServerError, "internal_error", nil)
		return
	}
	loans := a.toolLogin
	for _, tool := range tools {
		status.Tools = append(status.Tools, loans.Status(tool))
	}
	reply(w, http.StatusOK, status)
}

// environmentImages answers the images the runtime holds for the picker
// (GET /intelligences/agent-environment/images).
func (a *API) environmentImages(w http.ResponseWriter, r *http.Request) {
	reply(w, http.StatusOK, a.environment.Images(r.Context(), a.Selected().Workspace, language(r)))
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
	workspace := a.Selected().Workspace
	if workspace == "" {
		fail(w, r, http.StatusBadRequest, "config_not_found", nil)
		return
	}
	lang := language(r)
	a.environment.BeginBuild(workspace)
	if !a.Work.Go(func(ctx context.Context) {
		a.environment.RunBuild(ctx, workspace, lang, func(ctx context.Context, onLine func(string)) error {
			return a.environment.Build(ctx, workspace, input.Force, lang, onLine)
		})
	}) {
		fail(w, r, http.StatusServiceUnavailable, "server_stopping", nil)
		return
	}
	reply(w, http.StatusOK, map[string]any{"state": "building", "output": []string{}})
}
