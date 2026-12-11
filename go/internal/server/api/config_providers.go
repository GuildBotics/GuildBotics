package api

import (
	"context"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/integrations"
	"guildbotics/go/internal/server/ops/commands"
	"guildbotics/go/internal/setup"
)

func (a *API) setupProviders(w http.ResponseWriter, _ *http.Request) {
	reply(w, 200, []any{
		map[string]any{"name": "branvil", "title": "GuildBotics", "kinds": []string{"ticket_service", "code_hosting_service"}, "avatar": false},
		map[string]any{"name": "slack", "title": "Slack", "kinds": []string{"chat_service"}, "avatar": true},
	})
}

func (a *API) branvilSetup(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name *string `json:"name,omitzero"`
	}
	if !decode(w, r, &req) {
		return
	}
	create := strings.HasSuffix(r.URL.Path, "/create")
	if create {
		if req.Name == nil {
			invalid(w, r, "name is required")
			return
		}
		if strings.Contains(*req.Name, "/") || !branvil.ValidAgentRepository(*req.Name+"/name") {
			invalid(w, r, "workspace must be one name, such as acme")
			return
		}
	}
	app := a.memberApp()
	if app == nil {
		refuse(w, r, &commands.Refusal{Status: 400, Code: "branvil", Key: "integrations.branvil.api.stopped"})
		return
	}
	if strings.HasSuffix(r.URL.Path, "/git_config") {
		helper := "!" + base.ManagedCLICommand(base.ManagedCLI(filepath.Dir(a.data)), "git-credential")
		helper = strings.NewReplacer("\\", "\\\\", "\"", "\\\"").Replace(helper)
		reply(w, 200, map[string]string{"git_config": "[credential \"" + app.BaseURL + "\"]\n\thelper =\n\thelper = \"" + helper + "\"\n"})
		return
	}
	if create {
		if err := app.SetupCreateWorkspace(*req.Name); err != nil {
			a.branvilSetupError(w, r, err, "repos_create_workspace")
			return
		}
	}
	rows, err := app.SetupWorkspaces()
	if err != nil {
		a.branvilSetupError(w, r, err, "repos_list_workspaces")
		return
	}
	reply(w, 200, map[string]any{"workspaces": rows})
}

func (a *API) branvilSetupError(w http.ResponseWriter, r *http.Request, err error, operation string) {
	translated := branvil.SetupError(err, operation)
	if problem, ok := errors.AsType[*base.ServiceError](translated); ok {
		status := 400
		if problem.IsUnavailable() {
			status = 503
		}
		params := []string{}
		args := problem.Args()
		for _, key := range slices.Sorted(maps.Keys(args)) {
			params = append(params, key, args[key])
		}
		refuse(w, r, &commands.Refusal{Status: status, Code: "branvil", Key: problem.Key(), Params: params})
		return
	}
	a.setupError(w, r, translated)
}

const slackApps = "https://api.slack.com/apps"

var slackDisplayName = regexp.MustCompile("[^a-z0-9._-]+")

func (a *API) slackRegistration(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"app_name"`
	}
	if !decode(w, r, &req) {
		return
	}
	if req.Name == "" {
		invalid(w, r, "app_name must not be empty")
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || utf8.RuneCountInString(name) > 35 {
		refuse(w, r, &commands.Refusal{Status: 400, Code: "invalid_slack_app_name", Key: "integrations.slack.setup.invalid_app_name"})
		return
	}
	display := strings.Trim(slackDisplayName.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if display == "" {
		display = "guildbotics"
	}
	manifest := map[string]any{
		"display_information": map[string]any{"name": name},
		"features":            map[string]any{"bot_user": map[string]any{"display_name": display, "always_online": true}},
		"oauth_config": map[string]any{"scopes": map[string]any{"bot": []string{
			"chat:write", "reactions:write", "channels:history", "groups:history", "im:history", "mpim:history", "channels:read", "groups:read", "users:read",
		}}},
		"settings": map[string]any{"socket_mode_enabled": true, "org_deploy_enabled": false, "token_rotation_enabled": false,
			"event_subscriptions": map[string]any{"bot_events": []string{"message.channels", "message.groups", "message.im", "message.mpim"}}},
	}
	text, err := base.CompactJSON(manifest)
	if err != nil {
		a.setupError(w, r, err)
		return
	}
	query := base.FormURLEncode([][2]string{{"new_app", "1"}, {"manifest_json", text}})
	reply(w, 200, map[string]any{"app_name": name, "app_directory_url": slackApps, "registration_url": slackApps + "?" + strings.ReplaceAll(query, "+", "%20")})
}

type tokenCheck struct {
	Bot      string   `json:"bot_token,omitzero"`
	App      string   `json:"app_token,omitzero"`
	Person   string   `json:"person_id,omitzero"`
	Channels []string `json:"channels,omitzero"`
}

func (a *API) checkedSlackSetup(w http.ResponseWriter, r *http.Request, root string) (setup.Setup, []setup.SlackMember, integrations.SlackProbe, bool) {
	if root == "" {
		return setup.Setup{}, nil, integrations.NewSlackProbe(""), true
	}
	service, err := a.setupAt(root)
	if err == nil {
		var address string
		address, err = service.SlackAddress()
		if err == nil {
			rows, readErr := service.SlackMembers()
			if readErr == nil {
				return service, rows, integrations.NewSlackProbe(address), true
			}
			err = readErr
		}
	}
	a.slackSetupError(w, r, err)
	return setup.Setup{}, nil, integrations.SlackProbe{}, false
}

func (a *API) slackSetupError(w http.ResponseWriter, r *http.Request, err error) {
	if file, ok := errors.AsType[*config.FileError](err); ok {
		code := "member_config_invalid"
		if filepath.ToSlash(file.Path) == filepath.ToSlash(filepath.Join(a.Selected().Workspace, ".guildbotics", "config", setup.ProjectFile)) ||
			strings.HasSuffix(filepath.ToSlash(file.Path), "/"+setup.ProjectFile) {
			code = "project_config_invalid"
		}
		refuse(w, r, &commands.Refusal{Status: 400, Code: code, Reason: file.Error(), Context: map[string]any{"path": file.Path}})
		return
	}
	a.setupError(w, r, err)
}

func (a *API) slackVerify(w http.ResponseWriter, r *http.Request) {
	var req tokenCheck
	if !decode(w, r, &req) {
		return
	}
	service, rows, probe, ok := a.checkedSlackSetup(w, r, a.Selected().Workspace)
	if !ok {
		return
	}
	var stored map[string]string
	if slices.ContainsFunc(rows, func(m setup.SlackMember) bool { return m.ID == req.Person }) {
		var err error
		stored, err = service.MemberSecrets(req.Person)
		if err != nil {
			a.slackSetupError(w, r, err)
			return
		}
	}
	reply(w, 200, verifySlackTokens(r.Context(), probe, req, stored))
}

func effectiveSlackToken(input, stored string) (string, string) {
	if input = strings.TrimSpace(input); input != "" {
		return input, "input"
	}
	if stored = strings.TrimSpace(stored); stored != "" {
		return stored, "stored"
	}
	return "", "none"
}

func jsonTextField(row map[string]any, key string) string {
	value, _ := row[key].(string)
	return value
}

func jsonObject(value any) map[string]any {
	row, _ := value.(map[string]any)
	return row
}

func verifySlackTokens(ctx context.Context, probe integrations.SlackProbe, input tokenCheck, stored map[string]string) map[string]any {
	bot, botSource := effectiveSlackToken(input.Bot, stored[setup.SlackBotToken])
	app, appSource := effectiveSlackToken(input.App, stored[setup.SlackAppToken])
	result := map[string]any{"bot_ok": false, "bot_user_id": "", "bot_display_name": "", "workspace": "", "bot_error": "", "bot_source": botSource,
		"scopes_ok": false, "scope_error": "", "scope_needed": "", "app_token_ok": false, "app_token_error": "", "app_token_source": appSource, "channels": []any{}}
check:
	for _, check := range []struct{ token, prefix, method, target string }{
		{bot, "xoxb-", "auth.test", "bot"},
		{app, "xapp-", "apps.connections.open", "app_token"},
	} {
		field := check.target + "_error"
		switch {
		case check.token == "":
			result[field] = "missing"
		case !strings.HasPrefix(check.token, check.prefix):
			result[field] = "wrong_token_type"
		default:
			answer, code, _ := probe.Call(ctx, check.method, check.token, nil)
			result[field] = code
			result[check.target+"_ok"] = code == ""
			if code != "" || check.target != "bot" {
				continue check
			}
			for _, pair := range [][2]string{{"bot_user_id", "user_id"}, {"bot_display_name", "user"}, {"workspace", "team"}} {
				result[pair[0]] = withoutSlackSecrets(jsonTextField(answer, pair[1]), bot, app)
			}
			_, code, needed := probe.Call(ctx, "conversations.list", bot, map[string]string{"limit": "1", "exclude_archived": "true", "types": "public_channel,private_channel"})
			result["scopes_ok"], result["scope_error"], result["scope_needed"] = code == "", code, needed
		}
	}
	if result["scopes_ok"] == true {
		var channels = []any{}
		for _, name := range input.Channels {
			if name = strings.TrimSpace(name); name != "" {
				_, code, _ := slackChannelHistory(ctx, probe, bot, name)
				channels = append(channels, map[string]any{"channel": withoutSlackSecrets(name, bot, app), "ok": code == "", "error": code})
			}
		}
		result["channels"] = channels
	}
	return result
}

func withoutSlackSecrets(value string, secrets ...string) string {
	for _, secret := range secrets {
		if secret != "" {
			value = strings.ReplaceAll(value, secret, "[REDACTED]")
		}
	}
	return value
}

func slackChannelHistory(ctx context.Context, probe integrations.SlackProbe, token, name string) (string, string, string) {
	reference := strings.TrimLeft(name, "#")
	id := reference
	if !setup.IsSlackChannelID(reference) {
		id = ""
		seen := map[string]bool{}
		for cursor := ""; id == ""; {
			answer, code, _ := probe.Call(ctx, "conversations.list", token, map[string]string{
				"limit": "200", "types": "public_channel,private_channel", "exclude_archived": "true", "cursor": cursor,
			})
			if code != "" {
				return "", code, "conversations.list"
			}
			channels, _ := answer["channels"].([]any)
			for _, value := range channels {
				channel := jsonObject(value)
				if jsonTextField(channel, "name") == reference {
					id = jsonTextField(channel, "id")
					break
				}
			}
			if id != "" {
				break
			}
			next := jsonTextField(jsonObject(answer["response_metadata"]), "next_cursor")
			if next == "" || seen[next] {
				return "", "not_found", "conversations.list"
			}
			seen[next], cursor = true, next
		}
	}
	_, code, _ := probe.Call(ctx, "conversations.history", token, map[string]string{"channel": id, "limit": "1"})
	return id, code, "conversations.history"
}

func (a *API) slackAvatar(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("name")
	if !config.ValidPersonID(id) {
		invalid(w, r, "person_id is not a member ID")
		return
	}
	if r.PathValue("provider") != "slack" {
		fail(w, r, 404, "avatar_provider_unknown", nil)
		return
	}
	root := a.Selected().Workspace
	service, rows, probe, ok := a.checkedSlackSetup(w, r, root)
	if !ok {
		return
	}
	pos := slices.IndexFunc(rows, func(m setup.SlackMember) bool { return m.ID == id })
	if pos < 0 {
		refuse(w, r, &commands.Refusal{Status: 400, Code: "person_not_found", Key: "app_api.errors.person_not_found.plain", Params: []string{"person", id}})
		return
	}
	member := rows[pos]
	if member.Human && member.User == "" {
		slackAvatarRefused(w, r, "avatar_account_missing", "user_id_missing")
		return
	}
	own, err := service.MemberSecrets(id)
	if err != nil {
		a.slackSetupError(w, r, err)
		return
	}
	token := own[setup.SlackBotToken]
	if member.Human && token == "" {
		for _, m := range rows {
			secrets, err := service.MemberSecrets(m.ID)
			if err != nil {
				a.slackSetupError(w, r, err)
				return
			}
			if token = secrets[setup.SlackBotToken]; token != "" {
				break
			}
		}
	}
	if token == "" {
		slackAvatarRefused(w, r, "avatar_token_missing", "token_missing")
		return
	}
	if member.User == "" {
		identity, code, _ := probe.Call(r.Context(), "auth.test", token, nil)
		if code != "" {
			slackAvatarFailed(w, r)
			return
		}
		member.User = jsonTextField(identity, "user_id")
	}
	answer, code, _ := probe.Call(r.Context(), "users.info", token, map[string]string{"user": member.User})
	switch code {
	case "":
	case "missing_scope":
		slackAvatarRefused(w, r, "avatar_missing_scope", "missing_scope")
		return
	default:
		slackAvatarFailed(w, r)
		return
	}
	profile := jsonObject(jsonObject(answer["user"])["profile"])
	for _, key := range []string{"image_512", "image_192", "image_72", "image_original"} {
		if address := jsonTextField(profile, key); address != "" {
			a.downloadSlackAvatar(w, r, service, root, id, address)
			return
		}
	}
	slackAvatarFailed(w, r)
}

func slackAvatarRefused(w http.ResponseWriter, r *http.Request, code, key string) {
	refuse(w, r, &commands.Refusal{Status: 400, Code: code, Key: "integrations.slack.setup." + key})
}

func slackAvatarFailed(w http.ResponseWriter, r *http.Request) {
	refuse(w, r, &commands.Refusal{Status: 500, Code: "avatar_import_failed", Params: []string{"provider", "Slack"}})
}

func (a *API) downloadSlackAvatar(w http.ResponseWriter, r *http.Request, service setup.Setup, root, id, address string) {
	request, err := http.NewRequestWithContext(r.Context(), http.MethodGet, address, nil)
	if err != nil || request.URL.User != nil {
		slackAvatarFailed(w, r)
		return
	}
	client := http.Client{Timeout: 15 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		slackAvatarFailed(w, r)
		return
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		slackAvatarFailed(w, r)
		return
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, setup.AvatarLimit+1))
	if err != nil {
		slackAvatarFailed(w, r)
		return
	}
	suffix := slackAvatarSuffix(response.Header.Get("Content-Type"), request.URL)
	timestamp, err := service.ChangeAvatar(id, "avatar"+suffix, data)
	if err == nil {
		a.showCodeHostMember(root, id)
	}
	a.slackSetupErrorOrAvatar(w, r, timestamp, err)
}

func (a *API) slackSetupErrorOrAvatar(w http.ResponseWriter, r *http.Request, timestamp int64, err error) {
	if err != nil {
		a.slackSetupError(w, r, err)
		return
	}
	reply(w, 200, map[string]any{"avatar_timestamp": timestamp})
}

func slackAvatarSuffix(contentType string, address *url.URL) string {
	mime := strings.ToLower(contentType)
	for _, pair := range [][2]string{{"png", ".png"}, {"jpeg", ".jpg"}, {"jpg", ".jpg"}, {"gif", ".gif"}, {"webp", ".webp"}} {
		if strings.Contains(mime, pair[0]) {
			return pair[1]
		}
	}
	suffix := strings.ToLower(filepath.Ext(address.Path))
	if slices.Contains([]string{".png", ".jpg", ".jpeg", ".gif", ".webp"}, suffix) {
		return suffix
	}
	return ".png"
}
