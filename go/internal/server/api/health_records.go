package api

import (
	"errors"
	"net/http"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/server/ops/commands"
	env "guildbotics/go/internal/server/ops/environment"
	"guildbotics/go/internal/server/ops/execution"
)

func (a *API) lastTurns(w http.ResponseWriter, _ *http.Request) {
	value := any([]any{})
	if root := a.Selected().Workspace; root != "" {
		value = a.recorder.Diagnostics(root).LastCLIAgentTurns()
	}
	reply(w, 200, value)
}

func (a *API) inferenceFailures(w http.ResponseWriter, _ *http.Request) {
	value := any(map[string]any{"llm": map[string]any{}, "jev": nil})
	if root := a.Selected().Workspace; root != "" {
		value = a.recorder.Diagnostics(root).InferenceFailures()
	}
	reply(w, 200, value)
}

func (a *API) systemAlerts(w http.ResponseWriter, r *http.Request) {
	var dismiss struct {
		ID string `json:"alert_id"`
	}
	if r.Method == http.MethodPost {
		if !decode(w, r, &dismiss) {
			return
		}
		if dismiss.ID == "" {
			fail(w, r, 422, "validation_error", nil)
			return
		}
	}
	root := a.Selected().Workspace
	if root == "" {
		reply(w, 200, map[string]any{"alerts": []any{}})
		return
	}
	conditions := append(a.environmentProblems(r, root), a.requesterProblems(root)...)
	a.healthMu.Lock()
	runtime, _ := base.ParseJSON([]byte(diagnosticJSON(a.scheduler.View())))
	store := a.recorder.Diagnostics(root)
	alerts, err := observability.ListSystemAlerts(store, runtime, conditions, dismiss.ID)
	a.healthMu.Unlock()
	if err != nil {
		lang := language(r)
		reason := base.DecodeReason(lang, err)
		if errors.Is(err, observability.ErrAlertState) {
			reason = base.T(lang, "app_api.errors.alert_state_invalid")
		}
		const code = "alert_state_unreadable"
		message := base.T(lang, "app_api.errors."+code, "path", store.AlertStatePath(), "reason", reason)
		if dismiss.ID != "" {
			refuse(w, r, &commands.Refusal{Status: 400, Code: code, Reason: message})
			return
		}
		alerts = append([]any{map[string]any{"id": code, "code": code, "severity": "critical", "reason": message, "actions": []any{}, "dismissible": false, "occurrence_count": 1,
			"person_id": "", "provider": "", "command": "", "trace_id": "", "opened_at": "", "updated_at": ""}}, alerts...)
	}
	reply(w, 200, map[string]any{"alerts": alerts})
}

// requesterProblems is why nobody can ask the team for work in the chat: the
// Hub has several people registered, or the workspace, whose members listen to
// a chat, has none with an account there.
func (a *API) requesterProblems(root string) []map[string]any {
	problem := func(code, severity string) []map[string]any {
		return []map[string]any{{"id": "requester", "code": code, "severity": severity, "opened_at": "", "updated_at": "", "occurrence_count": 1,
			"person_id": "", "command": "", "provider": "", "trace_id": "", "reason": "", "actions": []any{"setup"}}}
	}
	humans, err := config.Humans(a.identityRoot, "")
	if err != nil {
		return nil
	}
	if len(humans) > 1 {
		return problem("requester_several", "critical")
	}
	provider, listeners, err := chatSubscribers(root, a.identityRoot)
	if err != nil || len(listeners) == 0 {
		return nil
	}
	settings := configDir(root)
	team, err := config.LoadTeam(settings, a.identityRoot)
	if err != nil {
		return nil
	}
	for _, member := range team.Members {
		if member.PersonType != "human" {
			continue
		}
		person, err := team.MemberSettings(settings, a.identityRoot, member.PersonID)
		if err != nil {
			return nil
		}
		account, _ := person["account_info"].(map[string]any)
		if user, _ := account["slack_user_id"].(string); provider != "slack" || user != "" {
			return nil
		}
	}
	return problem("requester_missing", "warning")
}

func (a *API) environmentProblems(r *http.Request, root string) []map[string]any {
	if a.environment == nil {
		return nil
	}
	lang := language(r)
	view, err := a.environment.Status(r.Context(), root, lang)
	if err != nil {
		return nil
	}
	return environmentAlertConditions(view, a.environmentTools(view.Members, lang))
}

func environmentAlertConditions(view env.Status, tools []environmentTool) []map[string]any {
	var problems []map[string]any
	add := func(person, slot, setting, reason string) {
		if reason == "" {
			return
		}
		id, code := "agent-environment:device", "agent_environment_unavailable"
		if view.Snapshot.Partial != "" {
			code = "agent_environment_partial"
		}
		switch setting {
		case "image_differs":
			id, code = "agent-environment:image", "agent_environment_image_differs"
		case "tool":
			id, code = "agent-environment:tool:"+slot, "agent_environment_tool_unavailable"
		}
		if person != "" {
			id, code = "agent-environment:"+person+":"+slot, "agent_environment_slot_blocked"
		}
		problems = append(problems, map[string]any{"id": id, "code": code, "severity": "warning",
			"opened_at": "", "updated_at": "", "occurrence_count": 1, "person_id": person, "command": slot,
			"provider": "", "trace_id": "", "setting": setting, "reason": reason, "actions": []any{"setup"}})
	}
	add("", "", view.ProblemSetting, view.Problem)
	add("", "", "image_differs", view.Warning)
	for _, tool := range tools {
		if len(tool.Members) != 0 {
			add("", tool.Name, "tool", tool.Problem)
		}
	}
	for _, member := range view.Members {
		for _, slot := range member.Slots {
			for _, problem := range slot.Problems {
				add(member.PersonID, slot.Slot, problem.Setting, problem.Reason)
			}
		}
	}
	return problems
}

func (a *API) memberStatus(w http.ResponseWriter, r *http.Request) {
	root, ok := a.requestedWorkspace(w, r)
	if !ok {
		return
	}
	if root == "" {
		fail(w, r, 400, "config_not_found", nil)
		return
	}
	now := a.now()
	current, err := execution.ActiveLimits(root, now)
	if err != nil {
		a.diagnosticResult(w, r, nil, err)
		return
	}
	limits := map[string]map[string]string{}
	if len(current) > 0 {
		roots := config.CommandRoots{Config: configDir(root), Templates: a.intelligenceTemplates()}
		team, err := config.LoadTeam(roots.Config, a.identityRoot)
		if err != nil {
			a.diagnosticResult(w, r, nil, err)
			return
		}
		for _, m := range team.Members {
			if m.PersonType != "agent" || !m.IsActive {
				continue
			}
			reset, limited, err := current.Ticket(roots, m.PersonID, team.Language)
			if err != nil {
				a.log.Warn("cannot check ticket limits", "person", m.PersonID, "error", err)
				continue
			}
			if limited {
				limits[m.PersonID] = map[string]string{"retry_after_at": reset}
			}
		}
	}
	result := map[string]any{"active_works": []any{}, "member_routines": []any{}, "rate_limits": limits}
	if root == a.Selected().Workspace {
		paused, err := a.boundary.Instructions.PausedWorks(root)
		if err != nil {
			a.diagnosticResult(w, r, nil, err)
			return
		}
		result["paused_works"] = paused
		view := a.scheduler.View()
		active, _ := view["active_works"].([]execution.Active)
		waits, err := a.threadWaits(r.Context(), root, paused, active)
		if err != nil {
			a.diagnosticResult(w, r, nil, err)
			return
		}
		result["thread_waits"] = waits
		var runners map[string]string
		if a.memberRuns != nil {
			runners = a.memberRuns.Runners()
		}
		type placed struct {
			execution.Active
			Runner string `json:"runner,omitzero"`
		}
		works := make([]placed, len(active))
		for i, work := range active {
			works[i] = placed{work, runners[work.ID]}
		}
		result["active_works"] = works
		result["member_routines"] = jsonObject(view["scheduler"])["member_routines"]
	}
	reply(w, 200, result)
}

func (a *API) controlMemberRun(w http.ResponseWriter, r *http.Request) {
	setting := a.commandSetting()
	id, action := r.PathValue("id"), r.PathValue("action")
	if setting.Workspace == "" || (action != "stop" && action != "resume") {
		http.NotFound(w, r)
		return
	}
	ok, err := a.boundary.Instructions.ControlRun(setting.Workspace, id, action, a.now(), func(payload any) error {
		return setting.AppendEvidence(observability.OpenRunStore(setting.Workspace), id, "work_instruction", payload)
	})
	if err != nil {
		a.diagnosticResult(w, r, nil, err)
		return
	}
	if !ok {
		fail(w, r, 409, "member_work_changed", nil)
		return
	}
	if action == "resume" {
		a.boundary.Wake("")
	}
	reply(w, 200, map[string]string{"id": id})
}
