package api

import (
	"errors"
	"io/fs"
	"net/http"
	"path/filepath"
	"slices"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/server/ops/commands"
)

// What the command screens offer and read (GET /commands/options,
// /commands/routine-options, /commands/files, /commands/files/{id} and
// /commands/files/{id}/execution-status), as the Python version answers
// them (app_api/command_catalog.py).

// ticketWorkflow is the command a routine runs when the screen picks none.
const ticketWorkflow = "workflows/ticket_driven_workflow"

// commandWorkspace is the requested workspace's directory, its commands and
// its team.
type commandWorkspace struct {
	dir   string
	roots config.CommandRoots
	team  config.Team
}

// commandWorkspace is the requested workspace to read, or false once it
// answered why there is none: none is selected, it has no project, or its
// team cannot be read.
func (a *API) commandWorkspace(w http.ResponseWriter, r *http.Request) (commandWorkspace, bool) {
	dir, ok := a.requestedWorkspace(w, r)
	if !ok {
		return commandWorkspace{}, false
	}
	return a.loadCommandWorkspace(w, r, dir)
}

func (a *API) loadCommandWorkspace(w http.ResponseWriter, r *http.Request, dir string) (commandWorkspace, bool) {
	if dir == "" {
		fail(w, r, http.StatusBadRequest, "config_not_found", map[string]any{"path": ""})
		return commandWorkspace{}, false
	}
	configDir := filepath.Join(dir, ".guildbotics", "config")
	project := filepath.Join(configDir, "team", "project.yml")
	if !config.HasProject(configDir) {
		fail(w, r, http.StatusBadRequest, "config_not_found", map[string]any{"path": project})
		return commandWorkspace{}, false
	}
	team, refusal := commands.LoadTeam(a.log, configDir, a.identityRoot)
	if refusal != nil {
		refuse(w, r, refusal)
		return commandWorkspace{}, false
	}
	roots := config.CommandRoots{Config: configDir, Templates: filepath.Join(a.commands.PackageDir(), "templates")}
	return commandWorkspace{dir, roots, team}, true
}

// catalogLanguage is the language the request asks for, else the project's.
func catalogLanguage(r *http.Request, project string) string {
	if asked := r.Header.Get(languageHeader); asked != "" {
		return base.Language(asked)
	}
	return base.Language(project)
}

// member is the member named by ID or name, "" for none named.
func (c commandWorkspace) member(named string) (string, bool) {
	if named == "" {
		return "", true
	}
	for _, m := range c.team.Members {
		if m.PersonID == named || m.Name == named {
			return m.PersonID, true
		}
	}
	return "", false
}

// commandOption is an option as the screens read it, in the frozen order.
type commandOption struct {
	Command         any                    `json:"command"`
	Label           any                    `json:"label"`
	Description     any                    `json:"description"`
	Category        any                    `json:"category"`
	Source          any                    `json:"source"`
	Path            any                    `json:"path"`
	Arguments       any                    `json:"arguments"`
	Inputs          any                    `json:"inputs"`
	RoutineEligible any                    `json:"routine_eligible"`
	Requirements    []commands.Requirement `json:"requirements"`
}

func (a *API) commandOptions(w http.ResponseWriter, r *http.Request) { a.listOptions(w, r, false) }

func (a *API) routineOptions(w http.ResponseWriter, r *http.Request) { a.listOptions(w, r, true) }

// listOptions answers the commands the member asked for may pick (the
// routines, for routine), each with what it needs.
func (a *API) listOptions(w http.ResponseWriter, r *http.Request, routine bool) {
	c, ok := a.commandWorkspace(w, r)
	if !ok {
		return
	}
	named := r.URL.Query().Get("person")
	person, found := c.member(named)
	if !found {
		available := []string{}
		for _, m := range c.team.Members {
			available = append(available, m.PersonID)
		}
		refuse(w, r, &commands.Refusal{Status: http.StatusBadRequest, Code: "person_not_found", Key: "app_api.errors.person_not_found.plain",
			Params: []string{"person", named}, Context: map[string]any{"identifier": named, "available": available}})
		return
	}
	listed, err := c.roots.Options(c.team.Language, person, routine)
	if err != nil {
		refuse(w, r, commands.Defect(a.log, err, "OSError"))
		return
	}
	facts := a.commands.Facts(r.Context(), a.commandSettingAt(c.dir), catalogLanguage(r, c.team.Language))
	options := []commandOption{}
	var eligible []string
	for _, l := range listed {
		o := l.Option
		options = append(options, commandOption{o["command"], o["label"], o["description"], o["category"], o["source"], o["path"],
			o["arguments"], o["inputs"], o["routine_eligible"], facts.Requirements(l.Needs)})
		if command, _ := o["command"].(string); o["routine_eligible"] == true {
			eligible = append(eligible, command)
		}
	}
	if !routine {
		reply(w, http.StatusOK, map[string]any{"options": options})
		return
	}
	chosen := ""
	if slices.Contains(eligible, ticketWorkflow) {
		chosen = ticketWorkflow
	} else if len(eligible) > 0 {
		chosen = eligible[0]
	}
	reply(w, http.StatusOK, map[string]any{"options": options, "default_command": chosen})
}

// executionStatus answers whether the shared file id, as the revision the
// screen read, is what its name runs for the member and can run now.
func (a *API) executionStatus(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	if !query.Has("expected_revision") {
		fail(w, r, http.StatusUnprocessableEntity, "validation_error", map[string]any{"errors": []any{
			map[string]any{"msg": "Field required", "loc": []any{"query", "expected_revision"}}}})
		return
	}
	c, ok := a.commandWorkspace(w, r)
	if !ok {
		return
	}
	named := query.Get("person")
	if named == "" {
		named = c.team.DefaultPersonID()
	}
	type status struct {
		Matches      bool                   `json:"matches_selected_file"`
		Requirements []commands.Requirement `json:"requirements"`
		Code         any                    `json:"blocking_code"`
		Context      map[string]any         `json:"blocking_context"`
	}
	person, found := c.member(named)
	if !found {
		reply(w, http.StatusOK, status{false, []commands.Requirement{}, "person_not_found", map[string]any{"identifier": named}})
		return
	}
	id := r.PathValue("id")
	path, err := c.roots.SelectedFile(id, c.team.Language)
	if err != nil {
		a.screenAnswer(w, r, nil, err)
		return
	}
	if path == "" {
		commandFileNotFound(w, r, id)
		return
	}
	blocked, requirements, err := a.commands.Evaluate(r.Context(), a.commandSettingAt(c.dir), c.roots, c.team, path, query.Get("expected_revision"),
		c.roots.SharedCommand(path, c.team.Language), person, catalogLanguage(r, c.team.Language))
	if err != nil {
		refuse(w, r, commands.Defect(a.log, err, "OSError"))
		return
	}
	if blocked == nil {
		reply(w, http.StatusOK, status{true, requirements, nil, map[string]any{}})
		return
	}
	reply(w, http.StatusOK, status{false, requirements, blocked.Code, blocked.Context})
}

func commandFileNotFound(w http.ResponseWriter, r *http.Request, id string) {
	refuse(w, r, &commands.Refusal{Status: http.StatusNotFound, Code: "command_file_not_found",
		Key: "app_api.errors.command_file_not_found.unknown", Params: []string{"file_id", id}})
}

// commandFiles answers the effective shared command files.
func (a *API) commandFiles(w http.ResponseWriter, r *http.Request) {
	c, ok := a.commandWorkspace(w, r)
	if !ok {
		return
	}
	files, err := c.roots.SharedFiles(c.team.Language)
	a.screenAnswer(w, r, files, err)
}

// commandFile answers the shared file id as its editor shows it.
func (a *API) commandFile(w http.ResponseWriter, r *http.Request) {
	c, ok := a.commandWorkspace(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	path, err := c.roots.SelectedFile(id, c.team.Language)
	if err != nil {
		a.screenAnswer(w, r, nil, err)
		return
	}
	if path == "" {
		commandFileNotFound(w, r, id)
		return
	}
	detail, err := c.roots.FileDetail(path, c.team.Language)
	a.screenAnswer(w, r, detail, err)
}

// screenAnswer answers what a screen reads, or why it cannot be read: a
// file gone meanwhile is the configuration's, any other error a defect.
func (a *API) screenAnswer(w http.ResponseWriter, r *http.Request, value map[string]any, err error) {
	switch {
	case err == nil:
		reply(w, http.StatusOK, value)
	case base.IsManagedLink(err):
		refuse(w, r, commands.PathRefusal(http.StatusBadRequest, "unsafe_host_path", err))
	case errors.Is(err, fs.ErrNotExist):
		a.log.Error("cannot read screen data", "error", err)
		path := ""
		if file, ok := errors.AsType[*config.FileError](err); ok {
			path = file.Path
		}
		fail(w, r, http.StatusBadRequest, "config_not_found", map[string]any{"path": path})
	default:
		a.log.Error("cannot read screen data", "error", err)
		errorType := "RuntimeError"
		if _, ok := errors.AsType[*fs.PathError](err); ok {
			errorType = "OSError"
		}
		fail(w, r, http.StatusInternalServerError, "internal_error", map[string]any{"error_type": errorType})
	}
}
