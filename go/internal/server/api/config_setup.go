package api

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/server/ops/commands"
	"guildbotics/go/internal/server/ops/scheduler"
	"guildbotics/go/internal/setup"
	"guildbotics/go/internal/workspace"
)

func configDir(root string) string { return filepath.Join(root, ".guildbotics", "config") }

func (a *API) sharedConfigWrites(root string) *base.SharedWrites {
	writes := base.NewSharedWrites(a.identityRoot, root)
	if a.configWriteTimeout > 0 {
		writes.Timeout = a.configWriteTimeout
	}
	return writes
}

func (a *API) setupAt(root string) (setup.Setup, error) {
	repo, err := config.NewRepository(a.sharedConfigWrites(root))
	return setup.Setup{Repository: repo, Templates: a.intelligenceTemplates(), Device: config.DeviceKey{MachineRoot: filepath.Dir(a.data), Keychain: a.keychain}}, err
}

func (a *API) setupError(w http.ResponseWriter, r *http.Request, err error) {
	if stale, ok := errors.AsType[*config.StaleConfigWriteError](err); ok {
		fail(w, r, 409, "config_changed", map[string]any{"path": stale.RelativePath, "revisions": stale.Revisions})
		return
	}
	if bad, ok := errors.AsType[*config.InvalidRevisionPathError](err); ok {
		refuse(w, r, &commands.Refusal{Status: 400, Code: "config_revision_invalid", Reason: bad.Reason})
		return
	}
	if _, ok := errors.AsType[*base.SharedWriteBusyError](err); ok {
		fail(w, r, 503, "config_busy", nil)
		return
	}
	if bad, ok := errors.AsType[*setup.InvalidInput](err); ok {
		invalid(w, r, bad.Reason)
		return
	}
	if rejected, ok := errors.AsType[*setup.Refusal](err); ok {
		refuse(w, r, &commands.Refusal{Status: 400, Code: rejected.Code, Key: rejected.Key, Params: rejected.Params})
		return
	}
	if unavailable, ok := errors.AsType[*setup.SecretsUnavailable](err); ok {
		refuse(w, r, &commands.Refusal{Status: 503, Code: "secret_store_unavailable", Params: []string{"reason", unavailable.Error()}})
		return
	}
	a.log.Error("configuration request failed", "error", err)
	fail(w, r, 500, "internal_error", map[string]any{"error_type": "RuntimeError"})
}

func (a *API) setupReply(w http.ResponseWriter, r *http.Request, result any, err error) {
	if err != nil {
		a.setupError(w, r, err)
		return
	}
	reply(w, 200, result)
}

func (a *API) revisionsReply(w http.ResponseWriter, r *http.Request, revisions config.Revisions, err error) {
	a.setupReply(w, r, map[string]any{"revisions": revisions}, err)
}

func (a *API) selectedSetup(w http.ResponseWriter, r *http.Request, project bool) (setup.Setup, string, bool) {
	root, resolved := a.requestedWorkspace(w, r)
	if !resolved {
		return setup.Setup{}, "", false
	}
	missing := "None"
	if root != "" {
		missing = filepath.Join(configDir(root), setup.ProjectFile)
		if info, err := os.Stat(missing); !project || err == nil && info.Mode().IsRegular() {
			service, err := a.setupAt(root)
			if err != nil {
				a.setupError(w, r, err)
			}
			return service, root, err == nil
		}
	}
	fail(w, r, 400, "project_not_found", map[string]any{"project": missing})
	return setup.Setup{}, "", false
}

func composedIn(w http.ResponseWriter, r *http.Request, root, named string) bool {
	dir := configDir(root)
	actual, err := base.NormalizePath(named, "")
	if err == nil && (actual == dir || sameDirectory(actual, dir)) {
		return true
	}
	fail(w, r, 409, "config_changed", map[string]any{"path": "config", "revisions": config.Revisions{}})
	return false
}

type projectRequest struct {
	setup.ProjectForm
	Directory *string          `json:"config_dir"`
	Expected  config.Revisions `json:"expected_revisions,omitzero"`
}

func (a *API) initProject(w http.ResponseWriter, r *http.Request) {
	var req projectRequest
	if !decode(w, r, &req) {
		return
	}
	if req.Directory == nil || req.Language == nil {
		invalid(w, r, "config_dir and language are required")
		return
	}
	if _, err := req.CheckedServices(); err != nil {
		a.setupError(w, r, err)
		return
	}
	dir := filepath.Clean(*req.Directory)
	parent := filepath.Dir(dir)
	if filepath.Base(dir) != "config" || filepath.Base(parent) != ".guildbotics" {
		invalid(w, r, "config_dir must be <workspace>/.guildbotics/config")
		return
	}
	root, err := environment.NewWorkspaceLocation(filepath.Dir(parent), a.intelligenceHome())
	if err != nil {
		refuse(w, r, &commands.Refusal{Status: 400, Code: "invalid_workspace_location", Reason: environment.Spoken(err, language(r))})
		return
	}
	if r.Header.Get(workspaceHeader) != "" {
		assigned, ok := a.resolveWorkspace(w, r, true)
		if !ok {
			return
		}
		if assigned != "" && assigned != root {
			fail(w, r, 409, "command_workspace_changing", nil)
			return
		}
	}
	service, err := a.setupAt(root)
	if err == nil {
		err = workspace.Register(a.data, root)
	}
	if err == nil {
		if app := a.memberApp(); app != nil {
			err = app.RegisterExecutionRoot(root, r.Header.Get(workspaceHeader))
		}
	}
	if err != nil {
		a.setupError(w, r, err)
		return
	}
	revisions, err := service.SaveProject(req.ProjectForm, nil, true)
	a.revisionsReply(w, r, revisions, err)
}

func (a *API) readProject(w http.ResponseWriter, r *http.Request) {
	service, root, ok := a.selectedSetup(w, r, true)
	if !ok {
		return
	}
	view, err := service.ReadProject()
	if err == nil {
		view["config_dir"] = configDir(root)
	}
	a.setupReply(w, r, view, err)
}

func (a *API) saveProject(w http.ResponseWriter, r *http.Request) {
	var req projectRequest
	if !decode(w, r, &req) {
		return
	}
	if req.Directory == nil || req.Language == nil {
		invalid(w, r, "config_dir and language are required")
		return
	}
	service, root, ok := a.selectedSetup(w, r, true)
	if !ok || !composedIn(w, r, root, *req.Directory) {
		return
	}
	revisions, err := service.SaveProject(req.ProjectForm, req.Expected, false)
	a.revisionsReply(w, r, revisions, err)
}

func (a *API) defaultPerson(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"person_id,omitzero"`
	}
	if !decode(w, r, &req) {
		return
	}
	if req.ID != "" && !config.ValidPersonID(req.ID) {
		invalid(w, r, "person_id is not a member ID")
		return
	}
	service, _, ok := a.selectedSetup(w, r, true)
	if !ok {
		return
	}
	revisions, err := service.SetDefaultPerson(req.ID)
	a.revisionsReply(w, r, revisions, err)
}

func (a *API) roles(w http.ResponseWriter, r *http.Request) {
	lang := "ja"
	if r.URL.Query().Has("language") {
		lang = r.URL.Query().Get("language")
	}
	if lang != "ja" && lang != "en" {
		invalid(w, r, "language must match ^(en|ja)$")
		return
	}
	data, err := os.ReadFile(filepath.Join(a.intelligenceTemplates(), "roles", "default."+lang+".yml"))
	if err != nil {
		a.setupError(w, r, err)
		return
	}
	document, err := config.ParseMapping(string(data))
	if err != nil {
		a.setupError(w, r, err)
		return
	}
	var rows = []map[string]any{}
	if value, found := document.Get("roles"); found {
		if roles, ok := value.(config.Mapping); ok {
			for _, key := range roles.Keys {
				role, ok := roles.Values[key].(config.Mapping)
				if ok {
					rows = append(rows, map[string]any{"role_id": key, "summary": setupText(role.Values["summary"]), "description": setupText(role.Values["description"])})
				}
			}
		}
	}
	reply(w, 200, map[string]any{"roles": rows})
}

func setupText(value any) string {
	if s, ok := value.(string); ok {
		return s
	}
	if value == nil {
		return ""
	}
	text, _ := base.CompactJSON(value)
	return text
}

func (a *API) writeMember(w http.ResponseWriter, r *http.Request) {
	var req struct {
		setup.MemberForm
		Directory *string          `json:"config_dir"`
		Expected  config.Revisions `json:"expected_revisions,omitzero"`
	}
	if !decode(w, r, &req) {
		return
	}
	if req.Directory == nil {
		invalid(w, r, "config_dir is required")
		return
	}
	id := r.PathValue("name")
	create := r.Method == http.MethodPost
	if create {
		id = req.ID
	} else if !config.ValidPersonID(id) {
		invalid(w, r, "person_id is not a member ID")
		return
	}
	service, root, ok := a.selectedSetup(w, r, false)
	if !ok || !composedIn(w, r, root, *req.Directory) {
		return
	}
	revisions, err := service.SaveMember(id, req.MemberForm, req.Expected, create)
	if err == nil {
		a.ensureCodeHostAgents(root)
		a.showCodeHostMember(root, id)
	}
	a.revisionsReply(w, r, revisions, err)
}

func (a *API) readMember(w http.ResponseWriter, r *http.Request) {
	service, root, ok := a.selectedSetup(w, r, false)
	if !ok {
		return
	}
	view, err := service.ReadMember(r.PathValue("name"))
	if err == nil {
		view["config_dir"] = configDir(root)
	}
	a.setupReply(w, r, view, err)
}

func (a *API) removeMember(w http.ResponseWriter, r *http.Request) {
	service, _, ok := a.selectedSetup(w, r, false)
	if !ok {
		return
	}
	revisions, err := service.RemoveMember(r.PathValue("name"))
	a.revisionsReply(w, r, revisions, err)
}

func (a *API) identities(w http.ResponseWriter, r *http.Request) {
	service, _, ok := a.selectedSetup(w, r, false)
	if !ok {
		return
	}
	rows, err := service.ListIdentities()
	a.setupReply(w, r, rows, err)
}

func (a *API) deleteIdentity(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("name")
	if !config.ValidPersonID(id) {
		invalid(w, r, "person_id is not a member ID")
		return
	}
	service, _, ok := a.selectedSetup(w, r, false)
	if !ok {
		return
	}
	revisions, err := service.DeleteIdentity(id)
	a.revisionsReply(w, r, revisions, err)
}

func (a *API) avatar(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("name")
	if !config.ValidPersonID(id) {
		invalid(w, r, "person_id is not a member ID")
		return
	}
	path := setup.AvatarPath(a.identityRoot, id)
	if path != "" {
		data, found, err := base.ReadHostFileIfPresent(path)
		if err == nil && found {
			w.Header().Set("Content-Type", mime.TypeByExtension(filepath.Ext(path)))
			w.Header().Set("Cache-Control", "no-cache")
			w.WriteHeader(200)
			_, _ = w.Write(data)
			return
		}
	}
	fail(w, r, 404, "avatar_not_found", nil)
}

func (a *API) uploadAvatar(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("name")
	if !config.ValidPersonID(id) {
		invalid(w, r, "person_id is not a member ID")
		return
	}
	reader, err := r.MultipartReader()
	if err != nil {
		invalid(w, r, "file is required")
		return
	}
	for {
		part, err := reader.NextPart()
		if err != nil {
			invalid(w, r, "file is required")
			return
		}
		if part.FormName() != "file" {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(part, setup.AvatarLimit+1))
		if err != nil {
			invalid(w, r, "the file could not be read")
			return
		}
		service, root, ok := a.selectedSetup(w, r, false)
		if !ok {
			return
		}
		timestamp, err := service.ChangeAvatar(id, part.FileName(), data)
		if err == nil {
			a.showCodeHostMember(root, id)
		}
		a.avatarReply(w, r, timestamp, err)
		return
	}
}

func (a *API) avatarReply(w http.ResponseWriter, r *http.Request, timestamp int64, err error) {
	if err != nil {
		_, refused := errors.AsType[*setup.Refusal](err)
		_, busy := errors.AsType[*base.SharedWriteBusyError](err)
		_, input := errors.AsType[*setup.InvalidInput](err)
		if !refused && !busy && !input {
			a.log.Error("cannot save avatar", "error", err)
			fail(w, r, 500, "avatar_save_failed", nil)
			return
		}
	}
	a.setupReply(w, r, map[string]any{"avatar_timestamp": timestamp}, err)
}

func (a *API) serviceSettings(w http.ResponseWriter, r *http.Request) {
	root, resolved := a.requestedWorkspace(w, r)
	if !resolved {
		return
	}
	if root == "" {
		fail(w, r, 400, "config_not_found", nil)
		return
	}
	var settings scheduler.Settings
	var err error
	var unreadable *scheduler.UnreadableSettings
	if r.Method == http.MethodGet {
		settings, err = scheduler.ReadSettings(root)
		if err != nil {
			unreadable = &scheduler.UnreadableSettings{Err: err}
		}
	} else {
		data, readErr := io.ReadAll(r.Body)
		if readErr != nil {
			invalid(w, r, readErr.Error())
			return
		}
		if len(strings.TrimSpace(string(data))) == 0 {
			data = []byte("{}")
		}
		settings, err = scheduler.UpdateSettings(root, data)
		unreadable, _ = errors.AsType[*scheduler.UnreadableSettings](err)
	}
	if unreadable != nil {
		path := scheduler.SettingsPath(root)
		refuse(w, r, &commands.Refusal{Status: 400, Code: "service_settings_invalid", Params: []string{"path", path, "reason", unreadable.Error()}, Context: map[string]any{"path": path}})
		return
	}
	if change, ok := errors.AsType[*scheduler.InvalidChange](err); ok {
		invalid(w, r, change.Error())
		return
	}
	a.setupReply(w, r, settings, err)
}
