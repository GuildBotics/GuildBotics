package api

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"path/filepath"
	"unicode/utf8"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/ops/commands"
	"guildbotics/go/internal/wire"
)

type troubleshootingFocus struct {
	View      string `json:"view,omitzero"`
	TraceID   string `json:"trace_id,omitzero"`
	Source    string `json:"source,omitzero"`
	PersonID  string `json:"person_id,omitzero"`
	Query     string `json:"query,omitzero"`
	SpanID    string `json:"span_id,omitzero"`
	CallID    string `json:"call_id,omitzero"`
	Timestamp string `json:"record_timestamp,omitzero"`
	Type      string `json:"record_type,omitzero"`
	Message   string `json:"record_message,omitzero"`
}

func (a *API) troubleshoot(w http.ResponseWriter, r *http.Request) {
	var request struct {
		ID      string                `json:"conversation_id"`
		Message string                `json:"message"`
		Person  *string               `json:"person"`
		Focus   *troubleshootingFocus `json:"focus"`
	}
	if !decode(w, r, &request, json.RejectUnknownMembers(true)) {
		return
	}
	if request.Focus == nil {
		request.Focus = &troubleshootingFocus{}
	}
	focus := request.Focus
	if focus.View == "" {
		focus.View = "trace"
	}
	if focus.View != "trace" && focus.View != "global" && focus.View != "memory" ||
		request.ID == "" || utf8.RuneCountInString(request.ID) > 128 || request.Message == "" {
		fail(w, r, 422, "validation_error", nil)
		return
	}
	release, ok := a.Admit()
	if !ok {
		fail(w, r, 409, "command_workspace_changing", nil)
		return
	}
	defer release()
	root := a.Selected().Workspace
	if root == "" {
		fail(w, r, 400, "config_not_found", nil)
		return
	}
	const command = "assistants/troubleshoot"
	roots := config.CommandRoots{Config: configDir(root), Templates: a.intelligenceTemplates()}
	team, err := config.LoadTeam(roots.Config, a.identityRoot)
	if err != nil {
		refuse(w, r, &commands.Refusal{Status: 502, Code: "troubleshooting_failed", Reason: err.Error()})
		return
	}
	person := team.DefaultPersonID()
	if request.Person != nil {
		person = *request.Person
	}
	path, err := roots.Resolve(command, team.Language, person)
	var access wire.CommandAccess
	if err == nil {
		access, err = roots.Access(path)
	}
	if err != nil {
		refuse(w, r, &commands.Refusal{Status: 502, Code: "troubleshooting_failed", Reason: err.Error()})
		return
	}
	message := diagnosticJSON(map[string]any{"question": request.Message, "focus": map[string]string{
		"view": focus.View, "trace_id": focus.TraceID, "source": focus.Source, "person_id": focus.PersonID, "query": focus.Query,
		"span_id": focus.SpanID, "call_id": focus.CallID, "record_timestamp": focus.Timestamp, "record_type": focus.Type, "record_message": focus.Message,
	},
		"directories": troubleshootingDirectories(root, a.identityRoot, access.Inspects)})
	if a.commands == nil {
		fail(w, r, 502, "troubleshooting_failed", nil)
		return
	}
	label := firstDiagnosticText(focus.TraceID, focus.View)
	started, refusal := a.commands.StartWork(a.commandSetting(), protocol.RunRequest{
		Command: command, Person: request.Person, Message: message,
	}, language(r), commands.Work{
		Source: "manual", Kind: "manual", Label: "troubleshoot:" + label,
		Attributes:   map[string]string{"troubleshooting.conversation_id": request.ID},
		PartOf:       [2]string{"troubleshooting", request.ID},
		Cwd:          filepath.Join(root, ".guildbotics", "local", "work", "troubleshooting"),
		FailedStatus: 502, FailedCode: "troubleshooting_failed",
		Result: &commands.ResultType{Name: "TroubleshootingResult", Valid: troubleshootingResult},
	})
	if refusal != nil {
		refuse(w, r, refusal)
		return
	}
	type finished struct {
		ran     commands.Ran
		refusal *commands.Refusal
	}
	done := make(chan finished, 1)
	if !a.Work.Go(func(ctx context.Context) {
		defer func() {
			if p := recover(); p != nil {
				done <- finished{refusal: commands.Defect(a.log, panicked{p}, "RuntimeError")}
			}
		}()
		ran, refused := started.Run(ctx)
		done <- finished{ran, refused}
	}) {
		fail(w, r, 503, "server_stopping", nil)
		return
	}
	result := <-done
	if result.refusal != nil {
		refuse(w, r, result.refusal)
		return
	}
	var answer wire.TroubleshootingResultJson
	_ = base.DecodeJSON(result.ran.Result, &answer)
	ids := []string{}
	store := a.recorder.Diagnostics(root)
	for _, id := range answer.TraceIds {
		if id != "" {
			detail, err := store.TraceDetail(id, nil)
			if err == nil && jsonObject(detail)["summary"] != nil {
				ids = append(ids, id)
			}
		}
	}
	reply(w, 200, map[string]any{"trace_id": result.ran.TraceID, "message": answer.Message, "trace_ids": ids})
}

func troubleshootingResult(raw jsontext.Value) bool {
	var payload map[string]any
	if base.DecodeJSON(raw, &payload) != nil || payload == nil {
		return false
	}
	_, present := payload["message"].(string)
	var answer wire.TroubleshootingResultJson
	return present && base.DecodeJSON(raw, &answer) == nil && len(answer.TraceIds) <= 10
}

func troubleshootingDirectories(root, identity string, scopes []wire.CommandAccessInspectsElem) map[string]string {
	dirs := map[string]string{}
	add := func(root, name, path string) {
		if info, err := base.WorkspaceArea(root).Stat(path); err == nil && info.IsDir() {
			if guest, err := environment.GuestPath(path); err == nil {
				dirs[name] = guest
			}
		}
	}
	for _, scope := range scopes {
		switch scope {
		case wire.CommandAccessInspectsElemConfig:
			dirs["templates"] = environment.CodeRoot + "/templates"
			add(root, "config", configDir(root))
			add(identity, "identities", filepath.Join(configDir(identity), "team", "members"))
		case wire.CommandAccessInspectsElemDiagnostics:
			add(root, "diagnostics", filepath.Join(root, ".guildbotics", "local", "run"))
		}
	}
	return dirs
}
