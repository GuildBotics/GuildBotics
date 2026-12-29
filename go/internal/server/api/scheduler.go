package api

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"guildbotics/go/internal/config"
	"guildbotics/go/internal/server/ops/commands"
	"guildbotics/go/internal/server/ops/scheduler"
	"guildbotics/go/internal/setup"
)

func (a *API) commandSetting() commands.Setting {
	return a.commandSettingAt(a.Selected().Workspace)
}

func (a *API) commandSettingAt(root string) commands.Setting {
	return commands.Setting{Data: a.data, IdentityRoot: a.identityRoot, Workspace: root,
		InstanceID: a.instanceID, MachineName: a.machineName, Log: a.log, Recorder: a.recorder, Now: a.now,
		Announce: a.announceRun}
}

func (a *API) announceRun(record map[string]any) {
	if watch := a.watch.Load(); watch != nil {
		(*watch)(record)
	}
	kind, _ := record["type"].(string)
	if record["source"] == "manual" && strings.HasPrefix(kind, "command.") && jsonObject(record["attributes"])["run.entry"] == "command" {
		if app := a.memberService(a.Selected().Workspace).Branvil; app != nil {
			app.Events.Publish("command", "commands", "")
		}
	}
}

func (a *API) schedulerOptions() scheduler.Options {
	setting := a.commandSetting()
	options := scheduler.Options{Setting: setting, Runner: a.commands, Host: a.memberService(setting.Workspace).Branvil,
		AttemptLimit: a.attemptLimit, Stopping: a.Shutdown.Stopping}
	options.CheckSecrets = func() error {
		service, err := a.setupAt(setting.Workspace)
		if err != nil {
			return err
		}
		for _, scope := range []config.Scope{config.IdentityScope, config.WorkspaceScope} {
			if _, err := service.Repository.Secrets(scope, service.Device).Values(); err != nil {
				return &setup.SecretsUnavailable{Err: err}
			}
		}
		return nil
	}
	if chat := a.serviceChat(setting); chat != nil {
		options.Chat = chat
	}
	return options
}

func (a *API) schedulerStatus(w http.ResponseWriter, _ *http.Request) {
	reply(w, http.StatusOK, a.scheduler.View())
}

func (a *API) schedulerStart(w http.ResponseWriter, r *http.Request) {
	release, ok := a.Admit()
	if !ok {
		fail(w, r, http.StatusConflict, "command_workspace_changing", nil)
		return
	}
	root, valid := a.requestedWorkspace(w, r)
	if !valid {
		release()
		return
	}
	if root != a.Selected().Workspace {
		release()
		fail(w, r, 409, "command_workspace_changing", nil)
		return
	}
	result := make(chan error, 1)
	if !a.Work.Go(func(ctx context.Context) {
		err := func() error {
			defer release()
			return a.scheduler.Start(ctx, a.schedulerOptions())
		}()
		result <- err
	}) {
		release()
		fail(w, r, http.StatusServiceUnavailable, "server_stopping", nil)
		return
	}
	err := <-result
	if err == nil {
		reply(w, http.StatusOK, a.scheduler.View())
		return
	}
	if errors.Is(err, scheduler.ErrServerStopping) {
		fail(w, r, http.StatusServiceUnavailable, "server_stopping", nil)
		return
	}
	a.log.Error("cannot start service", "error", err)
	a.schedulerStartError(w, r, err)
}

func (a *API) schedulerStartError(w http.ResponseWriter, r *http.Request, err error) {
	if _, ok := errors.AsType[*setup.SecretsUnavailable](err); ok {
		a.setupError(w, r, err)
		return
	}
	if file, ok := errors.AsType[*config.FileError](err); ok {
		refuse(w, r, &commands.Refusal{Status: 400, Code: "member_config_invalid", Reason: file.Error(), Context: map[string]any{"path": file.Path}})
		return
	}

	if owner, ok := errors.AsType[*scheduler.AlreadyRunning](err); ok {
		fail(w, r, http.StatusConflict, "service_already_running", owner.Owner)
		return
	}
	if start, ok := errors.AsType[*scheduler.StartError](err); ok {
		switch start.Code {
		case "service_settings_invalid":
			path := filepath.Join(a.Selected().Workspace, ".guildbotics", "local", "service.yml")
			refuse(w, r, &commands.Refusal{Status: 400, Code: start.Code, Params: []string{"path", path, "reason", start.Error()},
				Context: map[string]any{"path": path}})
		default:
			fail(w, r, http.StatusBadRequest, start.Code, nil)
		}
		return
	}
	if _, ok := errors.AsType[*os.PathError](err); ok {
		fail(w, r, http.StatusServiceUnavailable, "service_path_unavailable", nil)
		return
	}
	fail(w, r, http.StatusInternalServerError, "internal_error", nil)
}

func (a *API) schedulerStop(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Force bool `json:"force,omitzero"`
	}
	if !decode(w, r, &request, json.RejectUnknownMembers(true)) {
		return
	}
	a.scheduler.Stop(request.Force, false)
	reply(w, http.StatusOK, a.scheduler.View())
}

func (a *API) ticketLoad(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	load, err := a.scheduler.TicketLoad(r.Context())
	if err != nil {
		a.branvilSetupError(w, r, err, "cards")
		return
	}
	reply(w, http.StatusOK, load)
}

// StartService starts the selected workspace's configured service on startup.
func (a *API) StartService(ctx context.Context, force bool) {
	if a.Selected().Workspace == "" || a.Shutdown.Stopping() {
		return
	}
	release, ok := a.Admit()
	if !ok {
		return
	}
	defer release()
	settings, err := scheduler.ReadSettings(a.Selected().Workspace)
	if err == nil && (force || settings.StartWithServer) {
		err = a.scheduler.Start(ctx, a.schedulerOptions())
	}
	if err != nil {
		a.log.Error("cannot start configured service", "error", err)
	}
}

// StopService drains the selected workspace's service before closing Branvil.
func (a *API) StopService(force, interrupt bool) { a.scheduler.Stop(force, interrupt) }
