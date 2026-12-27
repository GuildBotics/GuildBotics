package api

import (
	"net/http"
	"os"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/server/ops/toollogin"
	"guildbotics/go/internal/setup"
)

type verification struct {
	Code, Status, Message, Target string
	Context                       map[string]any
}

func (v verification) value() map[string]any {
	if v.Context == nil {
		v.Context = map[string]any{}
	}
	return map[string]any{"code": v.Code, "status": v.Status, "message": v.Message, "target": v.Target,
		"context": v.Context}
}

func checkStatus(ok bool) string {
	if ok {
		return "ok"
	}
	return "error"
}

// diagnosticDefault is what the default slot of name's mapping names: the
// workspace's, or else the templates'.
func diagnosticDefault(root, templates, name, prefix string) (string, error) {
	for _, dir := range []string{configDir(root), templates} {
		mapping, err := config.ReadMapping(dir, "intelligences/"+name+"_mapping.yml")
		if base.IsManagedLink(err) {
			return "", err
		}
		if os.IsNotExist(err) {
			continue
		}
		value := jsonTextField(mapping, "default")
		if rest, valid := strings.CutPrefix(value, prefix+"/"); valid {
			return strings.SplitN(rest, "/", 2)[0], nil
		}
		return "", nil
	}
	return "", nil
}

// configuredProviderKey is the workspace's default model provider and the
// environment variable its API key is read from.
func configuredProviderKey(root, templates string) (provider, key string, err error) {
	if provider, err = diagnosticDefault(root, templates, "model", "models"); err != nil {
		return "", "", err
	}
	keys, err := setup.ProviderEnvKeys(templates, configDir(root))
	return provider, keys[provider], err
}

func configuredProvider(project map[string]any, name string, services ...string) bool {
	entries := jsonObject(project["services"])
	for _, key := range services {
		if strings.EqualFold(jsonTextField(jsonObject(entries[key]), "name"), name) {
			return true
		}
	}
	return false
}

func (a *API) verify(w http.ResponseWriter, r *http.Request) {
	root, resolved := a.requestedWorkspace(w, r)
	if !resolved {
		return
	}
	lang := language(r)
	status := a.status(root, lang)
	project, _ := status["project_file"].(string)
	var checks []verification
	said := func(code, status, target string, ctx map[string]any, params ...string) {
		checks = append(checks, verification{code, status, base.T(lang, "app_api.verify."+code+"."+status, params...), target, ctx})
	}
	said("config_project_file", checkStatus(status["project_file_exists"] == true), firstDiagnosticText(project, "None"), nil)
	var secretOK bool
	if a.keychain != nil {
		_, _, err := a.keychain.Read()
		secretOK = err == nil
	}
	said("secret_store", checkStatus(secretOK), "", nil)
	active := []string{}
	if root == "" || !config.HasProject(configDir(root)) {
		checks = append(checks, verification{"team_load", "error", base.T(lang, "app_api.errors.config_not_found"), "", map[string]any{"error_type": "AppApiError"}})
	} else if team, err := config.LoadTeam(configDir(root), a.identityRoot); err != nil {
		checks = append(checks, verification{"team_load", "error", environment.Spoken(err, lang), "", map[string]any{"error_type": "ValueError"}})
	} else {
		said("team_load", "ok", "", nil)
		for _, member := range team.Members {
			if member.IsActive {
				active = append(active, member.PersonID)
			}
		}
		said("active_members", checkStatus(len(active) != 0), "", map[string]any{"active_members": active})
		templates := a.intelligenceTemplates()
		provider, key, err := configuredProviderKey(root, templates)
		ctx := map[string]any{"provider": provider}
		if err != nil {
			checks = append(checks, verification{"llm_provider", "error", environment.Spoken(err, lang), "", ctx})
		} else if key != "" {
			present := a.commands != nil && a.commands.HasHostSecret(a.commandSetting(), key)
			state := checkStatus(present)
			checks = append(checks, verification{"llm_api_key", state, base.T(lang, "app_api.verify.key."+state, "key", key), key, ctx})
		} else {
			said("llm_provider", "warning", "", ctx)
		}
		if a.environment != nil {
			if view, err := a.environment.Status(r.Context(), root, lang); err == nil && view.Problem == "" {
				said("agent_environment", "ok", "", nil)
			} else if err == nil {
				checks = append(checks, verification{"agent_environment", "error", view.Problem, "", nil})
			} else {
				checks = append(checks, verification{"agent_environment", "error", err.Error(), "", nil})
			}
		} else {
			said("agent_environment", "error", "", nil)
		}
		tool, err := diagnosticDefault(root, templates, "cli_agent", "cli_agents")
		if err != nil {
			checks = append(checks, verification{"cli_agent_mapping", "error", environment.Spoken(err, lang), "", nil})
		} else if info, ok := toollogin.Find(tool); ok && a.toolLogin != nil {
			if problem := a.toolLogin.Refusal(info, lang, "own"); problem == "" {
				said("cli_agent_environment", "ok", tool, nil, "tool", tool)
			} else {
				checks = append(checks, verification{"cli_agent_environment", "error", problem, tool, nil})
			}
		} else {
			said("cli_agent_mapping", "warning", "", nil)
		}
		checks = append(checks, a.verifyProviders(root, lang, active)...)
	}
	all, warnings, failures := []any{}, []any{}, []any{}
	for _, row := range checks {
		value := row.value()
		all = append(all, value)
		switch row.Status {
		case "warning":
			warnings = append(warnings, value)
		case "error":
			failures = append(failures, value)
		}
	}
	if r.Context().Err() != nil {
		return
	}
	ok := len(failures) == 0
	if root != "" {
		observability.OpenTrace(a.recorder.Diagnostics(root), "diagnostics").Command("verify").Announced(a.announceRun).
			Event("verify.completed", map[string]any{"ok": ok, "checks": all})
	}
	reply(w, http.StatusOK, struct {
		OK            bool           `json:"ok"`
		Config        map[string]any `json:"config"`
		ActiveMembers []string       `json:"active_members"`
		Checks        []any          `json:"checks"`
		Warnings      []any          `json:"warnings"`
		Errors        []any          `json:"errors"`
	}{ok, status, active, all, warnings, failures})
}

func (a *API) verifyProviders(root, lang string, active []string) []verification {
	doc, _ := config.ReadProject(configDir(root))
	slack := configuredProvider(doc, "slack", "chat_service")
	if !slack && !configuredProvider(doc, "branvil", "code_hosting_service", "ticket_service") {
		return nil
	}
	service, setupErr := a.setupAt(root)
	var checks []verification
	for _, person := range active {
		var member setup.SlackMember
		err := setupErr
		if err == nil {
			member, err = service.SlackMember(person)
		}
		if err == nil {
			member.Secrets, err = service.MemberSecrets(person)
		}
		if err != nil {
			checks = append(checks, verification{"member_credentials", "error", base.T(lang, "app_api.verify.member_credentials.error", "person", person), "", map[string]any{"person_id": person}})
		} else if slack {
			for _, row := range setup.SlackCredentialChecks(member, lang) {
				checks = append(checks, verification{row.Code, row.Status, row.Message, row.Target, row.Context})
			}
		}
	}
	return checks
}
