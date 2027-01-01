package api

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/server/ops/commands"
	"guildbotics/go/internal/server/ops/execution"
	"guildbotics/go/internal/setup"
	"guildbotics/go/internal/workspace"
)

const workspaceHeader = "X-GuildBotics-Workspace"

type workspaceRequest struct {
	Directory *string `json:"workspace_dir"`
}

func sameDirectory(a, b string) bool {
	x, err := os.Stat(a)
	y, other := os.Stat(b)
	return err == nil && other == nil && x.IsDir() && y.IsDir() && os.SameFile(x, y)
}

func (a *API) requestedWorkspace(w http.ResponseWriter, r *http.Request) (string, bool) {
	return a.resolveWorkspace(w, r, false)
}

func (a *API) resolveWorkspace(w http.ResponseWriter, r *http.Request, allowNew bool) (string, bool) {
	if len(r.Header.Values(workspaceHeader)) == 0 {
		return a.Selected().Workspace, true
	}
	name := r.Header.Get(workspaceHeader)
	if !branvil.ValidAgentRepository(name + "/repo") {
		fail(w, r, 400, "validation_error", nil)
		return "", false
	}
	app := a.memberApp()
	if app == nil {
		fail(w, r, 503, "config_not_found", nil)
		return "", false
	}
	root, err := app.ExecutionRoot(name)
	// Only config/init can create a named workspace via RegisterExecutionRoot.
	var missing *branvil.AppError
	if allowNew && errors.As(err, &missing) && missing.Status == http.StatusNotFound {
		return "", true
	}
	if err != nil {
		a.setupError(w, r, err)
	}
	return root, err == nil
}

func (a *API) configStatus(w http.ResponseWriter, r *http.Request) {
	root, ok := a.requestedWorkspace(w, r)
	if ok {
		reply(w, 200, a.status(root, language(r)))
	}
}

func (a *API) status(root, lang string) map[string]any {
	result := map[string]any{
		"branvil_available": a.codeHost, "cwd": "", "workspace": nil, "workspace_name": nil, "config_dir": nil,
		"project_file": nil, "project_file_exists": false, "storage_dir": nil, "machine_state_dir": a.data,
		"workspace_state_dir": nil, "workspace_local_dir": nil, "workspace_problem": "", "input_store_problem": "",
	}
	if _, err := workspace.Registered(a.data); err != nil {
		result["workspace_problem"] = a.registryProblem(err, lang)
	}
	if root == "" {
		return result
	}
	dir := configDir(root)
	file := filepath.Join(dir, setup.ProjectFile)
	result["workspace"], result["storage_dir"], result["config_dir"], result["project_file"], result["project_file_exists"] = root, root, dir, file, config.HasProject(dir)
	result["workspace_state_dir"] = filepath.Join(root, ".guildbotics", "state")
	result["workspace_local_dir"] = filepath.Join(root, ".guildbotics", "local")
	if app := a.memberApp(); app != nil {
		if name, err := app.AgentWorkspace(root); err == nil && name != "" {
			result["workspace_name"] = name
		}
	}
	return result
}

func (a *API) registryProblem(err error, lang string) string {
	return base.T(lang, "safe_paths.registry", "path", filepath.Join(a.data, "workspaces.json"), "reason", err.Error())
}

func (a *API) workspaces(w http.ResponseWriter, r *http.Request) {
	roots, err := workspace.Registered(a.data)
	if err != nil {
		refuse(w, r, &commands.Refusal{Status: 400, Code: "unsafe_host_path", Reason: a.registryProblem(err, language(r))})
		return
	}
	reply(w, 200, emptySlice(roots))
}

func (a *API) forgetWorkspace(w http.ResponseWriter, r *http.Request) {
	var req workspaceRequest
	if !decode(w, r, &req) {
		return
	}
	if req.Directory == nil {
		invalid(w, r, "workspace_dir is required")
		return
	}
	named, err := base.NormalizePath(*req.Directory, "")
	if err != nil {
		a.setupError(w, r, err)
		return
	}
	a.switching.RLock()
	defer a.switching.RUnlock()
	if a.refuseProtected(w, r, named) {
		return
	}
	if _, found, err := base.ReadHostFileIfPresent(a.moveJournal()); err != nil || found {
		fail(w, r, 503, "config_busy", nil)
		return
	}
	if _, err := workspace.Registered(a.data); err != nil {
		refuse(w, r, &commands.Refusal{Status: 400, Code: "unsafe_host_path", Reason: a.registryProblem(err, language(r))})
		return
	}
	if app := a.memberApp(); app != nil {
		if err := app.ForgetExecutionRoot(named); err != nil {
			a.setupError(w, r, err)
			return
		}
	}
	if _, err := workspace.Unregister(a.data, named); err != nil {
		refuse(w, r, &commands.Refusal{Status: 400, Code: "unsafe_host_path", Reason: a.registryProblem(err, language(r))})
		return
	}
	a.workspaces(w, r)
}

func (a *API) switchWorkspace(w http.ResponseWriter, r *http.Request) {
	var req workspaceRequest
	if !decode(w, r, &req) {
		return
	}
	if req.Directory == nil {
		invalid(w, r, "workspace_dir is required")
		return
	}
	requested, release := a.lockWorkspaceSelection(*req.Directory)
	if release == nil {
		refuse(w, r, a.activeSwitchRefusal(true))
		return
	}
	if r.Header.Get(workspaceHeader) != "" {
		root, ok := a.requestedWorkspace(w, r)
		if !ok || root == "" || root != *req.Directory {
			release()
			if ok {
				fail(w, r, 409, "command_workspace_changing", nil)
			}
			return
		}
	}
	if status, ok := a.runWorkspaceSwitch(w, r, requested, release); ok {
		reply(w, 200, status)
	}
}

// Reselection shares the lock with running work. Keep the selected spelling
// even when the same directory was named differently on this volume.
func (a *API) lockWorkspaceSelection(requested string) (string, func()) {
	if release, ok := a.Admit(); ok {
		current := a.Selected().Workspace
		root, err := environment.WorkspaceLocation(requested, a.intelligenceHome())
		if err == nil && current != "" && (root == current || sameDirectory(root, current)) {
			return current, release
		}
		release()
	}
	if !a.switching.TryLock() {
		return "", nil
	}
	return requested, a.switching.Unlock
}

// runWorkspaceSwitch takes over the selection lock and finishes before shutdown.
func (a *API) runWorkspaceSwitch(w http.ResponseWriter, r *http.Request, requested string, release func()) (map[string]any, bool) {
	result := make(chan switchResult, 1)
	if !a.Work.Go(func(context.Context) {
		switched := func() switchResult {
			defer release()
			return a.selectWorkspace(requested, language(r))
		}()
		result <- switched
	}) {
		release()
		fail(w, r, 503, "server_stopping", nil)
		return nil, false
	}
	switched := <-result
	switch {
	case switched.refused != nil:
		refuse(w, r, switched.refused)
	case switched.err != nil:
		a.setupError(w, r, switched.err)
	default:
		return switched.status, true
	}
	return nil, false
}

type switchResult struct {
	status  map[string]any
	refused *commands.Refusal
	err     error
}

func (a *API) activeSwitchRefusal(admitted bool) *commands.Refusal {
	status := a.scheduler.View()
	if !admitted && status["has_active_work"] != true {
		return nil
	}
	rows, _ := status["active_works"].([]execution.Active)
	scheduled, _ := status["scheduler"].(map[string]any)
	events, _ := status["events"].(map[string]any)
	count := len(rows)
	if admitted {
		count = max(1, count)
	}
	return &commands.Refusal{Status: 409, Code: "workspace_switch_blocked_by_active_work", Context: map[string]any{
		"active_work_count": count, "scheduler_state": scheduled["state"], "events_state": events["state"],
	}}
}

func (a *API) selectWorkspace(requested, lang string) switchResult {
	path, err := base.NormalizePath(requested, "")
	if err == nil {
		path = filepath.Clean(path)
		info, statErr := os.Stat(path)
		code := ""
		switch {
		case errors.Is(statErr, os.ErrNotExist):
			if _, err := os.Lstat(path); err == nil {
				code = "workspace_not_directory"
			} else {
				code = "workspace_not_found"
			}
		case info != nil && !info.IsDir():
			code = "workspace_not_directory"
		}
		if code != "" {
			return switchResult{refused: &commands.Refusal{Status: 400, Code: code, Context: map[string]any{"workspace_dir": path}}}
		}
	}
	root, err := environment.WorkspaceLocation(requested, a.intelligenceHome())
	if err != nil {
		return switchResult{refused: &commands.Refusal{Status: 400, Code: "unsafe_host_path", Reason: environment.Spoken(err, lang)}}
	}
	if root, err = workspace.Spelled(a.data, root); err != nil {
		return switchResult{err: err}
	}
	// Recheck under the final lock: another switch may have completed
	// before we acquired exclusive access.
	previous := a.Selected().Workspace
	same := root == previous || (previous != "" && sameDirectory(root, previous))
	if same {
		root = previous
	} else if refused := a.activeSwitchRefusal(false); refused != nil {
		return switchResult{refused: refused}
	}
	if _, err := workspace.EnsureWorkspaceIdentity(a.identityRoot, root, a.now()); err != nil {
		return switchResult{err: err}
	}
	if !same {
		if err := execution.Recover(a.identityRoot, root); err != nil {
			return switchResult{err: err}
		}
		if previous != "" {
			if err := a.recorder.Diagnostics(previous).FinishSystemSession(); err != nil {
				return switchResult{err: err}
			}
		}
	}
	// An explicit startup root may not yet be the persisted selection.
	if err := workspace.WriteActive(a.data, root); err != nil {
		return switchResult{err: err}
	}
	if same {
		return switchResult{status: a.status(root, lang)}
	}
	a.selection.Store(&Selected{Workspace: root})
	a.setDiagnosticLevel(a.debugSettings(root))
	a.pruneDiagnostics(root)
	a.pruneDeviceArtifacts()
	a.ensureCodeHostAgents(root, a.memberApp())
	a.StartSystemSession()
	diagnostics := a.recorder.Diagnostics(root)
	events := execution.EventBus{Diagnostics: diagnostics, Now: a.now}
	events.Publish("workspace.changed", map[string]any{"workspace": root}, execution.Origin{})
	if app := a.memberApp(); app != nil {
		app.Events.Publish("workspace.changed", "workspace", "")
	}
	return switchResult{status: a.status(root, lang)}
}

func (a *API) StartSystemSession() {
	if root := a.Selected().Workspace; root != "" {
		if err := a.recorder.Diagnostics(root).StartSystemSession(a.instanceID); err != nil {
			a.log.Warn("cannot start system transcript", "error", err)
		}
	}
}

func (a *API) FinishSystemSession() {
	if root := a.Selected().Workspace; root != "" {
		if err := a.recorder.Diagnostics(root).FinishSystemSession(); err != nil {
			a.log.Warn("cannot finish system transcript", "error", err)
		}
	}
}

func (a *API) ensureCodeHostAgents(root string, app *branvil.App) {
	if app == nil {
		return
	}
	team, err := config.LoadTeam(configDir(root), a.identityRoot)
	if err != nil {
		return
	}
	var agents [][2]string
	for _, m := range team.Members {
		if m.PersonType == "agent" {
			agents = append(agents, [2]string{m.PersonID, m.Name})
		}
	}
	if err := app.EnsureAgents(agents); err != nil {
		a.log.Warn("cannot refresh code host agents", "error", err)
	}
}

func (a *API) showCodeHostMember(root, id string) {
	app := a.memberApp()
	if app == nil {
		return
	}
	team, err := config.LoadTeam(configDir(root), a.identityRoot)
	if err != nil {
		return
	}
	var person config.Member
	humans := 0
	for _, member := range team.Members {
		if member.PersonID == id {
			person = member
		}
		if member.PersonType == "human" {
			humans++
		}
	}
	account := id
	switch {
	case person.PersonType == "agent":
	case person.PersonType == "human" && humans == 1:
		account, err = app.OwnerName()
	default:
		return
	}
	var data []byte
	if err == nil {
		data, _, err = setup.ReadAvatar(a.identityRoot, id)
	}
	if err == nil {
		err = app.ShowIdentity(account, person.Name, data)
	}
	if err != nil {
		a.log.Warn("cannot show member in code host", "person", id, "error", err)
	}
}

func (a *API) team(w http.ResponseWriter, r *http.Request) {
	root, ok := a.requestedWorkspace(w, r)
	if !ok {
		return
	}
	empty := map[string]any{"project": map[string]any{"name": "", "language_code": "en", "language_name": "English"}, "members": []any{}, "default_person_id": "", "problem": ""}
	if root == "" {
		reply(w, 200, empty)
		return
	}
	service, err := a.setupAt(root)
	if err != nil {
		a.setupError(w, r, err)
		return
	}
	stored, err := service.ListMembers()
	if err != nil {
		a.setupError(w, r, err)
		return
	}
	rows := []any{}
	problems := []string{}
	missing := []any{}
	for _, row := range stored {
		hasIdentity := row["identity"] == true
		delete(row, "identity")
		rows = append(rows, row)
		if !hasIdentity {
			missing = append(missing, row)
			path := filepath.Join(configDir(a.identityRoot), "team", "members", row["person_id"].(string), "identity.yml")
			problems = append(problems, base.T(language(r), "member_config.identity_missing", "path", path))
		}
	}
	dir := configDir(root)
	if !config.HasProject(dir) {
		empty["members"] = rows
		reply(w, 200, empty)
		return
	}
	team, err := config.LoadTeam(dir, a.identityRoot)
	if err != nil {
		if file, ok := errors.AsType[*config.FileError](err); ok && strings.Contains(file.Path+string(filepath.Separator), string(filepath.Separator)+"members"+string(filepath.Separator)) {
			project, readErr := service.Repository.ReadConfig(setup.ProjectFile)
			if readErr != nil {
				a.setupError(w, r, readErr)
				return
			}
			var value any
			if project != nil {
				value, _ = project.Value()
			}
			form, _ := value.(map[string]any)
			lang, _ := form["language"].(string)
			lang = config.LanguageCode(lang)
			label := lang
			switch lang {
			case "ja":
				label = "日本語"
			case "en":
				label = "English"
			}
			name, _ := form["name"].(string)
			empty["project"] = map[string]any{"name": name, "language_code": lang, "language_name": label}
			empty["members"], empty["problem"] = rows, environment.Spoken(err, language(r))
			reply(w, 200, empty)
			return
		}
		a.setupError(w, r, err)
		return
	}
	answer, err := team.ScreenSummary(dir)
	if err == nil {
		members, _ := answer["members"].([]any)
		answer["members"] = append(members, missing...)
		answer["problem"] = strings.Join(problems, "\n")
	}
	a.setupReply(w, r, answer, err)
}
