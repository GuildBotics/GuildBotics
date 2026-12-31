package api

import (
	"encoding/hex"
	"encoding/json/v2"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/hubtask"
)

type hubPhase struct {
	Kind    string
	Phase   string
	Commit  *string
	Subject *string
	Since   string
}

func hubUpdateDirectory(executable string) string {
	builds := filepath.Dir(executable)
	dir := filepath.Dir(builds)
	name := filepath.Base(dir)
	if filepath.Base(builds) != "builds" || (name != "Hub" && !strings.HasPrefix(name, "Hub-")) {
		return ""
	}
	parent := filepath.Dir(dir)
	switch filepath.Base(executable) {
	case "current.exe":
		if filepath.Base(parent) == hubtask.StateDir {
			return dir
		}
	case "current":
		if filepath.Base(parent) == "guildbotics" || strings.HasSuffix(parent, string(filepath.Separator)+filepath.Join("Library", "Application Support", "GuildBotics")) {
			return dir
		}
	}
	return ""
}

func (a *API) announceHubStatus() {
	if app := a.memberApp(); app != nil {
		app.Events.Publish("hub_status_changed", "hub", "")
	}
}

func (a *API) drainHub(reason string, force bool) bool {
	a.hubMu.Lock()
	phase := &hubPhase{Kind: reason, Phase: "draining", Since: a.now().UTC().Format(time.RFC3339Nano)}
	if reason == "update" && a.hubPhase != nil {
		phase.Commit, phase.Subject = a.hubPhase.Commit, a.hubPhase.Subject
	}
	a.hubPhase = phase
	running := a.scheduler.RequestShutdown(a.Shutdown.Request, force)
	a.hubMu.Unlock()
	a.announceHubStatus()
	return running
}

func (a *API) setHubStatus(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Clear   bool    `json:"clear,omitzero"`
		Phase   string  `json:"phase,omitzero"`
		Commit  string  `json:"commit,omitzero"`
		Subject *string `json:"subject"`
	}
	if !decode(w, r, &request) {
		return
	}
	a.hubMu.Lock()
	if a.Shutdown.Stopping() {
		a.hubMu.Unlock()
		reply(w, 200, map[string]any{})
		return
	}
	var phase *hubPhase
	if !request.Clear {
		if _, err := hex.DecodeString(request.Commit); request.Phase != "preparing" ||
			len(request.Commit) != 40 || err != nil || request.Subject == nil {
			a.hubMu.Unlock()
			fail(w, r, 400, "validation_error", nil)
			return
		}
		phase = &hubPhase{Kind: "update", Phase: "preparing", Commit: &request.Commit,
			Subject: request.Subject, Since: a.now().UTC().Format(time.RFC3339Nano)}
	}
	a.hubPhase = phase
	a.hubMu.Unlock()
	a.announceHubStatus()
	reply(w, 200, map[string]any{})
}

func (a *API) confirmHubUpdate(w http.ResponseWriter, r *http.Request) {
	var request struct {
		SHA *string `json:"sha"`
	}
	if !decode(w, r, &request) {
		return
	}
	if request.SHA == nil {
		fail(w, r, 422, "validation_error", nil)
		return
	}
	a.hubMu.Lock()
	defer a.hubMu.Unlock()
	if a.Shutdown.Stopping() {
		fail(w, r, 409, "server_stopping", nil)
		return
	}
	if a.hubUpdateDir == "" {
		fail(w, r, 409, "hub_update_changed", nil)
		return
	}
	status, err := base.ReadHubUpdateStatus(a.hubUpdateDir)
	if err == nil {
		if status == nil || status.Manual == nil || status.Manual.SHA != *request.SHA {
			fail(w, r, 409, "hub_update_changed", nil)
			return
		}
		err = status.Manual.Confirm(a.hubUpdateDir)
	}
	if err != nil {
		a.log.Warn("Hub update confirmation", "error", err)
		fail(w, r, 500, "hub_update_confirmation_failed", nil)
		return
	}
	a.announceHubStatus()
	reply(w, 200, map[string]any{})
}

func (a *API) hubStatus(w http.ResponseWriter, _ *http.Request) {
	var current, target map[string]any
	var operation, update any
	var manual bool
	var build struct {
		SHA     *string `json:"sha"`
		Subject *string `json:"subject"`
		Tag     *string `json:"tag"`
		Remote  string  `json:"remote,omitzero"`
	}
	data, err := os.ReadFile(filepath.Join(filepath.Dir(a.intelligenceTemplates()), "..", "hub-build.json"))
	if err == nil && base.DecodeJSON(data, &build) == nil && build.SHA != nil && build.Subject != nil {
		current = map[string]any{"sha": *build.SHA, "subject": *build.Subject, "tag": build.Tag, "url": nil}
	}
	a.hubMu.Lock()
	phase := a.hubPhase
	a.hubMu.Unlock()
	app := a.memberApp()
	if phase != nil {
		if phase.Kind == "update" && phase.Commit != nil {
			target = map[string]any{"sha": *phase.Commit, "subject": phase.Subject, "url": nil}
		}
		var jobs any = 0
		if app != nil {
			jobs, _ = app.RunningCIJobs()
		}
		operation = map[string]any{"kind": phase.Kind, "phase": phase.Phase, "since": phase.Since, "commit": phase.Commit,
			"waiting": map[string]any{"runs": a.scheduler.ActiveCount(), "ci_jobs": jobs}}
	}
	root := a.Selected().Workspace
	if current != nil && root != "" && app != nil && build.Remote != "" {
		if project, err := config.ReadProject(configDir(root)); err == nil {
			service := jsonObject(jsonObject(project["services"])["code_hosting_service"])
			if strings.EqualFold(jsonTextField(service, "name"), "branvil") {
				agent := app.Agent("", "", "", nil)
				if repo, ok := agent.RepositoryFromRemote(build.Remote); ok {
					for _, version := range []map[string]any{current, target} {
						if version != nil {
							version["url"] = agent.CommitURL(repo, jsonTextField(version, "sha"))
						}
					}
				}
			}
		}
	}
	if a.hubUpdateDir != "" {
		if state, err := base.ReadHubUpdateStatus(a.hubUpdateDir); err == nil && state != nil {
			if state.Manual == nil {
				update = state
			} else {
				manual = true
				confirmed, _ := state.Manual.Confirmed(a.hubUpdateDir)
				update = struct {
					Kind string `json:"kind"`
					base.HubManualUpdate
					Confirmed bool `json:"confirmed"`
				}{state.Kind, *state.Manual, confirmed}
			}
		}
	}
	result := map[string]any{"current": nil, "target": nil, "operation": operation, "update": update, "clients": a.clients()}
	if a.hubUpdateDir != "" {
		if prefs, err := base.ReadHubPreferences(a.hubUpdateDir); err == nil {
			if build.SHA != nil && prefs.Until == *build.SHA {
				prefs.Until = ""
			}
			if manual && prefs.Paused && prefs.Until == "" {
				result["update"] = nil
			}
			result["preferences"] = prefs
			if check := hubCheck(a.hubUpdateDir); check != nil && check.Channel == prefs.Channel {
				if build.SHA != nil && check.SHA == *build.SHA {
					check.State = "current"
				}
				result["check"] = check
			}
		}
	}
	if current != nil {
		result["current"] = current
	}
	if target != nil {
		result["target"] = target
	}
	reply(w, 200, result)
}

func hubCheck(dir string) *base.HubCheck {
	raw, err := os.ReadFile(filepath.Join(dir, base.HubUpdateStateFile))
	var state struct {
		Check *base.HubCheck `json:"check"`
	}
	if err != nil || json.Unmarshal(raw, &state) != nil {
		return nil
	}
	return state.Check
}

func (a *API) setHubPreferences(w http.ResponseWriter, r *http.Request) {
	var p base.HubPreferences
	if !decode(w, r, &p) {
		return
	}
	a.hubMu.Lock()
	defer a.hubMu.Unlock()
	if a.hubUpdateDir == "" {
		fail(w, r, 409, "hub_update_changed", nil)
		return
	}
	if p.Channel != "stable" && p.Channel != "preview" {
		fail(w, r, 422, "validation_error", nil)
		return
	}
	old, err := base.ReadHubPreferences(a.hubUpdateDir)
	// A pause during preparation takes effect after the active switch.
	if err != nil || ((a.hubPhase != nil || a.Shutdown.Stopping()) && (!p.Paused || old.Channel != p.Channel || p.Until != "")) {
		fail(w, r, 409, "hub_update_changed", nil)
		return
	}
	if p.Until != "" {
		check := hubCheck(a.hubUpdateDir)
		if check == nil || check.Channel != p.Channel || check.State != "available" || !p.Paused || !old.Paused || old.Channel != p.Channel || check.SHA != p.Until {
			fail(w, r, 409, "hub_update_changed", nil)
			return
		}
	}
	if err := p.Save(a.hubUpdateDir); err != nil {
		fail(w, r, 500, "hub_update_confirmation_failed", nil)
		return
	}
	a.announceHubStatus()
	reply(w, 200, map[string]any{})
}
