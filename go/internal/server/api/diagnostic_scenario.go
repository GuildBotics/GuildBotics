package api

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/ops/commands"
	"guildbotics/go/internal/setup"
	"guildbotics/go/internal/wire"
)

func diagnosticCheck(lang, section, code, status, person string, context map[string]any) setup.ProviderCheck {
	if context == nil {
		context = map[string]any{}
	}
	return setup.ProviderCheck{Section: section, Code: code, Status: status, Person: person, Context: context,
		Message: base.T(lang, "app_api.diagnostics."+code+"."+status, "env_key", jsonTextField(context, "env_key"))}
}

func failedDiagnostic(lang, section, code, person, message string, context map[string]any) setup.ProviderCheck {
	row := diagnosticCheck(lang, section, code, "error", person, context)
	row.Message = strings.TrimRight(row.Message, ".。") + ": " + message
	return row
}

func (a *API) diagnosticScenario(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		fail(w, r, 422, "validation_error", nil)
		return
	}
	release, ok := a.Admit()
	if !ok {
		fail(w, r, 409, "command_workspace_changing", nil)
		return
	}
	defer release()
	root, valid := a.requestedWorkspace(w, r)
	if !valid {
		return
	}
	setting := a.commandSettingAt(root)
	// Stream progress on the original request so disconnecting still cancels
	// the probes. Other callers receive a single JSON result.
	const streamType = "application/x-ndjson"
	var stream *jsontext.Encoder
	if r.Header.Get("Accept") == streamType {
		w.Header().Set("Content-Type", streamType)
		stream = jsontext.NewEncoder(w)
		setting.Waiting = func(waiting bool) {
			if r.Context().Err() == nil {
				_ = json.MarshalEncode(stream, map[string]bool{"waiting_for_capacity": waiting})
				_ = http.NewResponseController(w).Flush()
			}
		}
	}
	lang, person := language(r), query.Get("person_id")
	checks, active, providers := []setup.ProviderCheck{}, []string{}, []string{}
	var trace observability.Trace
	var payload map[string]any
	if root != "" {
		trace = observability.OpenTrace(a.recorder.Diagnostics(root), "diagnostics").Command("diagnostics").
			Person(person).Announced(a.announceRun)
		defer trace.DiagnosticTerminal(r.Context(), &payload,
			base.T(lang, "app_api.errors.command_cancelled"))()
	}
	team, setupErr := a.diagnosticMembers(root, lang)
	if setupErr != nil {
		checks = append(checks, failedDiagnostic(lang, "config", "config_load", "", setupErr.Error(), nil))
	} else {
		project, _ := config.ReadProject(configDir(root))
		branvil := configuredProvider(project, "branvil", "code_hosting_service", "ticket_service")
		slack := configuredProvider(project, "slack", "chat_service")
		if branvil {
			providers = append(providers, "branvil")
		}
		if slack {
			providers = append(providers, "slack")
		}
		checks = append(checks, diagnosticCheck(lang, "config", "config_load", "ok", "", nil))
		members := []config.Member{}
		for _, member := range team.Members {
			if person != "" && member.PersonID == person || person == "" && member.IsActive && member.PersonType != "human" {
				members = append(members, member)
				active = append(active, member.PersonID)
			}
		}
		switch {
		case len(members) == 0:
			code := "active_members"
			if query.Has("person_id") {
				code = "member_not_found"
			}
			checks = append(checks, diagnosticCheck(lang, "members", code, "error", person, nil))
		case members[0].PersonType == "human":
			checks = append(checks, diagnosticCheck(lang, "members", "human_member_reference", "ok", person, nil))
		default:
			if !members[0].IsActive {
				checks = append(checks, diagnosticCheck(lang, "members", "member_inactive", "warning", person,
					map[string]any{"inactive_members": []string{person}}))
			}
			checks = append(checks, diagnosticCheck(lang, "members", "active_members", "ok", "", map[string]any{"members": active}))
			checks = append(checks, a.llmDiagnostic(r, setting, active[0], trace))
			for _, member := range members {
				if r.Context().Err() != nil {
					return
				}
				checks = append(checks, a.cliDiagnostic(r, setting, team.Language, member.PersonID, trace))
			}
		}
		if len(members) > 0 && branvil {
			checks = append(checks, a.branvilDiagnostic(root, lang))
		}
		if len(members) > 0 && slack {
			service, err := a.setupAt(root)
			var rows []setup.SlackMember
			for _, member := range members {
				if err != nil {
					break
				}
				var row setup.SlackMember
				row, err = service.SlackMember(member.PersonID)
				if err == nil {
					row, err = service.DiagnosticMember(row)
				}
				if err == nil {
					rows = append(rows, row)
				}
			}
			if err != nil {
				checks = append(checks, failedDiagnostic(lang, "config", "config_load", "", err.Error(), nil))
			} else {
				checks = append(checks, SlackProviderChecks(r.Context(), service, rows, lang)...)
			}
		}
	}
	warnings, failures := []setup.ProviderCheck{}, []setup.ProviderCheck{}
	for _, row := range checks {
		switch row.Status {
		case "warning":
			warnings = append(warnings, row)
		case "error":
			failures = append(failures, row)
		}
	}
	ok = len(failures) == 0
	if root != "" {
		if r.Context().Err() != nil {
			return
		}
		payload = map[string]any{"ok": ok, "active_members": active, "checks": checks, "scope_person_id": person}
		if setupErr == nil {
			payload["providers"] = providers
		}
	}
	result := map[string]any{"ok": ok, "active_members": active, "checks": checks, "warnings": warnings, "errors": failures}
	if stream != nil {
		_ = json.MarshalEncode(stream, result)
		return
	}
	reply(w, 200, result)
}

func (a *API) diagnosticMembers(root, lang string) (config.Team, error) {
	if root == "" {
		return config.Team{}, errors.New(base.T(lang, "app_api.errors.config_not_found"))
	}
	return config.LoadTeam(configDir(root), a.identityRoot)
}

func (a *API) branvilDiagnostic(root, lang string) setup.ProviderCheck {
	row := setup.ProviderCheck{Section: "branvil", Code: "branvil_workspace", Status: "error", Context: map[string]any{}}
	if app := a.memberApp(); app != nil {
		name, err := app.AgentWorkspace(root)
		switch {
		case err != nil:
			row.Message = err.Error()
		case name == "":
			row.Message = base.T(lang, "setup.provider_unconfigured", "target", root)
		default:
			row.Status, row.Target = "ok", name
			row.Message = base.T(lang, "integrations.branvil.provider.workspace", "workspace", name)
		}
	} else {
		row.Message = base.T(lang, "integrations.branvil.api.stopped")
	}
	return row
}

func (a *API) diagnosticProbe(r *http.Request, setting commands.Setting, command, person string, trace observability.Trace) (wire.CommandReplyJson, string, bool) {
	lang := language(r)
	if a.commands == nil {
		return wire.CommandReplyJson{}, base.T(lang, "app_api.errors.internal_error"), false
	}
	parent := filepath.Join(a.data, "run", "diagnostics")
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return wire.CommandReplyJson{}, err.Error(), false
	}
	dir, err := os.MkdirTemp(parent, "check-")
	if err != nil {
		return wire.CommandReplyJson{}, err.Error(), false
	}
	defer os.RemoveAll(dir)
	result, refused := a.commands.Diagnostic(r.Context(), setting, protocol.RunRequest{
		Command: command, Person: &person,
		Message: "This is a read-only diagnostics check. Reply with exactly OK. Do not create, modify, delete, or inspect unrelated files.",
	}, lang, dir, trace)
	if refused != nil {
		return result, jsonTextField(refusalBody(lang, refused), "message"), false
	}
	if result.Failure != nil {
		return result, result.Failure.Message, false
	}
	return result, "", true
}

func (a *API) llmDiagnostic(r *http.Request, setting commands.Setting, person string, trace observability.Trace) setup.ProviderCheck {
	lang := language(r)
	templates := a.intelligenceTemplates()
	provider, key, err := configuredProviderKey(setting.Workspace, templates)
	ctx := map[string]any{"provider": provider}
	if err != nil {
		return failedDiagnostic(lang, "llm", "llm_api_key", person, environment.Spoken(err, lang), ctx)
	}
	if key != "" &&
		(a.commands == nil || !a.commands.HasHostSecret(setting, key)) {
		ctx["env_key"] = key
		row := diagnosticCheck(lang, "llm", "llm_api_key", "error", person, ctx)
		row.Credential = true
		return row
	}
	result, message, ok := a.diagnosticProbe(r, setting, "diagnostics/llm", person, trace)
	if ok {
		return diagnosticCheck(lang, "llm", "llm_live_call", "ok", person, ctx)
	}
	ctx["error_type"] = "CommandError"
	if failure := result.Failure; failure != nil {
		ctx["error_type"] = firstDiagnosticText(failure.InferenceErrorType, failure.Type)
		if failure.InferenceCategory != "" {
			ctx["category"] = failure.InferenceCategory
		}
	}
	return failedDiagnostic(lang, "llm", "llm_live_call", person, message, ctx)
}

func (a *API) cliDiagnostic(r *http.Request, setting commands.Setting, projectLang, person string, trace observability.Trace) setup.ProviderCheck {
	lang := language(r)
	root := setting.Workspace
	roots := config.CommandRoots{Config: configDir(root), Templates: a.intelligenceTemplates()}
	name := "diagnostics/cli_agent"
	path, err := roots.Resolve(name, projectLang, person)
	brain := "default"
	if err == nil {
		var meta config.Declaration
		meta, err = roots.Metadata(path)
		raw, _ := meta.Metadata.Get("brain")
		if value, ok := raw.(string); ok {
			brain = value
		}
	}
	var guest wire.ResolvedGuestJson
	if err == nil {
		guest, err = config.ResolveGuest(roots, root, a.identityRoot, person)
	}
	if err != nil {
		return failedDiagnostic(lang, "cli_agent", "cli_agent_brain", person, environment.Spoken(err, lang), map[string]any{"error_type": "ValueError"})
	}
	definition := guest.Brains[brain]
	if definition.Kind == wire.ResolvedBrainKindInvalid {
		var reason string
		_ = base.DecodeJSON(definition.Definition["error"], &reason)
		return failedDiagnostic(lang, "cli_agent", "cli_agent_brain", person, reason, map[string]any{"error_type": "ValueError"})
	}
	if definition.Kind != wire.ResolvedBrainKindAiCli {
		row := diagnosticCheck(lang, "cli_agent", "cli_agent_brain", "error", person, map[string]any{"brain": brain})
		row.Message = base.T(lang, "app_api.diagnostics.cli_agent_no_tool")
		return row
	}
	var tool string
	_ = base.DecodeJSON(definition.Definition["adapter"], &tool)
	outcome, message, ok := a.diagnosticProbe(r, setting, name, person, trace)
	var row setup.ProviderCheck
	switch {
	case ok:
		row = cliDiagnosticOutcome(lang, person, outcome.TextOutput, "", 0)
	case outcome.Failure != nil && outcome.Failure.CliAgentResult != nil:
		raw := *outcome.Failure.CliAgentResult
		var stdout, stderr string
		code := int64(1)
		_ = base.DecodeJSON(raw["stdout"], &stdout)
		_ = base.DecodeJSON(raw["stderr"], &stderr)
		_ = base.DecodeJSON(raw["returncode"], &code)
		row = cliDiagnosticOutcome(lang, person, stdout, stderr, code)
	default:
		name := "CommandError"
		if outcome.Failure != nil {
			name = outcome.Failure.Type
		}
		row = failedDiagnostic(lang, "cli_agent", "cli_agent_brain", person, message, map[string]any{"error_type": name})
	}
	row.Target = tool
	return row
}

func cliDiagnosticOutcome(lang, person, stdout, stderr string, code int64) setup.ProviderCheck {
	if code == 0 && strings.TrimSpace(stdout) != "" {
		return diagnosticCheck(lang, "cli_agent", "cli_agent_brain", "ok", person, nil)
	}
	shorten := func(value string) string {
		text := []rune(strings.TrimSpace(value))
		if len(text) > 1000 {
			return string(text[:1000]) + "..."
		}
		return string(text)
	}
	stdout, stderr = shorten(stdout), shorten(stderr)
	key := "cli_agent_exit"
	ctx := map[string]any{"stdout": stdout, "stderr": stderr, "returncode": code}
	if code == 0 {
		key = "cli_agent_empty"
		ctx = map[string]any{"empty_stdout": true, "stderr": stderr}
	}
	details := base.T(lang, "app_api.diagnostics.cli_agent_no_stderr")
	if stderr != "" {
		details = "stderr: " + stderr
	} else if stdout != "" {
		details = "stdout: " + stdout
	}
	row := diagnosticCheck(lang, "cli_agent", "cli_agent_brain", "error", person, ctx)
	row.Message = base.T(lang, "app_api.diagnostics."+key, "returncode", strconv.FormatInt(code, 10)) + " " + details
	return row
}
