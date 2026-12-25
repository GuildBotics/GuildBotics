package api

import (
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/server/ops/commands"
)

// Changes to the shared command files from the command screens, as the
// Python version makes them (AppRuntime._write_shared_commands): POST
// /commands/files, PUT and DELETE /commands/files/{id} and POST
// /commands/author/apply. Each runs under the workspace's shared write lock
// without comparing config revisions: a change names the revision of the
// very file it read instead.

// fileRequestLimit is the most a request carrying one file may hold: its
// content escaped as JSON, up to six bytes per byte, and the rest. A
// request over it holds a file too large, and is refused as one.
const fileRequestLimit = 6*config.MaxCommandFileBytes + 64<<10

// decodeFile reads a request carrying files into v, unknown members
// refused; false once it answered why it cannot.
func decodeFile(w http.ResponseWriter, r *http.Request, v any) bool {
	body, err := io.ReadAll(r.Body)
	if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
		refuseChange(w, r, config.TooLarge())
		return false
	}
	if err == nil {
		err = base.DecodeJSON(body, v, json.RejectUnknownMembers(true))
	}
	if err != nil {
		invalid(w, r, err.Error())
		return false
	}
	return true
}

func (a *API) createCommandFile(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Command *string              `json:"command"`
		Format  config.CommandFormat `json:"format"`
		Content *string              `json:"content"`
	}
	if !decodeFile(w, r, &request) {
		return
	}
	if request.Command == nil || request.Format == "" {
		invalid(w, r, "command and format are required")
		return
	}
	a.writeCommands(w, r, func(c config.CommandRoots, writer *base.Writer, language string) (map[string]any, error) {
		return c.CreateFile(writer, *request.Command, request.Format, request.Content, language)
	})
}

func (a *API) updateCommandFile(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Content          *string `json:"content"`
		ExpectedRevision *string `json:"expected_revision"`
	}
	if !decodeFile(w, r, &request) {
		return
	}
	if request.Content == nil || request.ExpectedRevision == nil {
		invalid(w, r, "content and expected_revision are required")
		return
	}
	id := r.PathValue("id")
	a.writeCommands(w, r, func(c config.CommandRoots, writer *base.Writer, language string) (map[string]any, error) {
		return c.UpdateFile(writer, id, *request.Content, *request.ExpectedRevision, language)
	})
}

func (a *API) deleteCommandFile(w http.ResponseWriter, r *http.Request) {
	if !r.URL.Query().Has("expected_revision") {
		invalid(w, r, "expected_revision is required")
		return
	}
	id, expected := r.PathValue("id"), r.URL.Query().Get("expected_revision")
	a.writeCommands(w, r, func(c config.CommandRoots, writer *base.Writer, language string) (map[string]any, error) {
		return c.DeleteFile(writer, id, expected, language)
	})
}

// applyCommandChanges applies the changes an assistant proposed and the
// person reviewed: one to ten, all or none.
func (a *API) applyCommandChanges(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Changes []config.Change `json:"changes"`
	}
	if !decodeFile(w, r, &request) {
		return
	}
	if len(request.Changes) < 1 || len(request.Changes) > 10 {
		invalid(w, r, "changes must hold 1 to 10 changes")
		return
	}
	for _, change := range request.Changes {
		file, revision := change.FileID != "", change.ExpectedRevision != ""
		valid := !file && !revision
		if change.Operation == config.OperationUpdate {
			valid = file && revision
		}
		if change.Operation == "" || change.Format == "" || !valid {
			invalid(w, r, "an update names file_id and expected_revision, a create neither")
			return
		}
	}
	a.writeCommands(w, r, func(c config.CommandRoots, writer *base.Writer, language string) (map[string]any, error) {
		return c.ApplyChanges(writer, request.Changes, language)
	})
}

// writeCommands runs change on the requested workspace's shared commands
// under its shared write lock, in the project's language.
func (a *API) writeCommands(w http.ResponseWriter, r *http.Request, change func(config.CommandRoots, *base.Writer, string) (map[string]any, error)) {
	dir, resolved := a.requestedWorkspace(w, r)
	if !resolved {
		return
	}
	if dir == "" {
		refuse(w, r, &commands.Refusal{Status: http.StatusConflict, Code: "workspace_not_configured",
			Key: "app_api.errors.workspace_not_configured.commands"})
		return
	}
	c, ok := a.loadCommandWorkspace(w, r, dir)
	if !ok {
		return
	}
	var result map[string]any
	err := a.sharedConfigWrites(c.dir).Transaction(func(writer *base.Writer) error {
		var err error
		result, err = change(c.roots, writer, c.team.Language)
		return err
	})
	if refused, ok := errors.AsType[*config.Refused](err); ok {
		refuseChange(w, r, refused)
		return
	}
	if _, busy := errors.AsType[*base.SharedWriteBusyError](err); busy {
		fail(w, r, http.StatusServiceUnavailable, "config_busy", nil)
		return
	}
	if base.IsManagedLink(err) {
		refuse(w, r, commands.PathRefusal(http.StatusBadRequest, "unsafe_host_path", err))
		return
	}
	if err != nil {
		a.log.Error("cannot change the configuration", "error", err)
		fail(w, r, http.StatusInternalServerError, "internal_error", map[string]any{"error_type": "RuntimeError"})
		return
	}
	reply(w, http.StatusOK, result)
}

// refuseChange answers a change refused.
func refuseChange(w http.ResponseWriter, r *http.Request, refused *config.Refused) {
	key := ""
	if refused.Reason == "" {
		key = "app_api.errors." + refused.Key
	}
	refuse(w, r, &commands.Refusal{Status: refused.Status, Code: refused.Code, Key: key, Params: refused.Params,
		Reason: refused.Reason, Context: refused.Context})
}
