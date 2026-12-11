package api

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/integrations"
	"guildbotics/go/internal/setup"
)

// SlackProviderChecks probes the provider for workspace diagnostics. A
// broken project is reported before any network request can be made.
func SlackProviderChecks(ctx context.Context, service setup.Setup, members []setup.SlackMember, lang string) []setup.ProviderCheck {
	address, err := service.SlackAddress()
	if err != nil {
		row := setup.ProviderCheck{Section: "slack", Code: "project_config_invalid", Status: "error", Message: err.Error(), Context: map[string]any{}}
		if file, ok := errors.AsType[*config.FileError](err); ok {
			row.Target = file.Path
			row.Context["path"] = file.Path
		}
		return []setup.ProviderCheck{row}
	}
	probe := integrations.NewSlackProbe(address)
	rows := []setup.ProviderCheck{}
	agents, subscriptions := false, false
	for _, member := range members {
		if member.Human {
			rows = append(rows, checkSlackHuman(member, lang))
			continue
		}
		agents = true
		if len(member.Channels) == 0 {
			continue
		}
		subscriptions = true
		rows = append(rows, checkSlackApp(ctx, probe, member, lang))
		rows = append(rows, checkSlackBot(ctx, probe, member, lang)...)
	}
	if agents && !subscriptions {
		rows = append(rows, slackCheck(lang, "slack_not_configured", "ok", "not_configured", "", false))
	}
	return rows
}

var slackUserID = regexp.MustCompile("^[UW][A-Z0-9]{8,}$")

func slackCheck(lang, code, status, key, person string, credential bool) setup.ProviderCheck {
	return setup.ProviderCheck{Section: "slack", Code: code, Status: status, Message: base.T(lang, "integrations.slack.setup."+key),
		Person: person, Credential: credential, Context: map[string]any{}}
}

func checkSlackHuman(member setup.SlackMember, lang string) setup.ProviderCheck {
	user := strings.TrimSpace(member.User)
	status, key := "error", "human_invalid"
	switch {
	case user == "":
		status, key = "warning", "human_missing"
	case slackUserID.MatchString(user):
		status, key = "ok", "human_configured"
	}
	row := slackCheck(lang, "human_slack_user_id", status, key, member.ID, false)
	row.Target = user
	return row
}

func checkSlackApp(ctx context.Context, probe integrations.SlackProbe, member setup.SlackMember, lang string) setup.ProviderCheck {
	const method = "apps.connections.open"
	key := config.PersonSecretName(member.ID, setup.SlackAppToken)
	if token := member.Secrets[setup.SlackAppToken]; token != "" {
		_, code, _ := probe.Call(ctx, method, token, nil)
		if code == "" {
			return slackCheck(lang, "slack_app_token", "ok", "app_valid", member.ID, true)
		}
		row := failedSlackCheck(lang, "slack_app_token_invalid", "app_failed", member.ID, method, code)
		row.Target = key
		return row
	}
	row := slackCheck(lang, "slack_app_token", "error", "app_missing", member.ID, true)
	row.Target = key
	return row
}

func checkSlackBot(ctx context.Context, probe integrations.SlackProbe, member setup.SlackMember, lang string) []setup.ProviderCheck {
	const method = "auth.test"
	token := member.Secrets[setup.SlackBotToken]
	if token == "" {
		row := slackCheck(lang, "slack_access", "error", "bot_missing", member.ID, true)
		row.Message = base.T(lang, "integrations.slack.setup.bot_missing", "key", config.PersonSecretName(member.ID, setup.SlackBotToken))
		row.Context["error_type"] = "ServiceError"
		return []setup.ProviderCheck{row}
	}
	identity, code, _ := probe.Call(ctx, method, token, nil)
	if code != "" {
		return []setup.ProviderCheck{failedSlackCheck(lang, "slack_access", "bot_failed", member.ID, method, code)}
	}
	botID := withoutSlackSecrets(jsonTextField(identity, "user_id"), token)
	auth := slackCheck(lang, "slack_bot_auth", "ok", "bot_valid", member.ID, true)
	auth.Context["bot_user_id"] = botID
	rows := []setup.ProviderCheck{auth}
	for _, subscription := range member.Channels {
		target := subscription.ID
		if target == "" {
			target = subscription.Name
		}
		id, code, method := slackChannelHistory(ctx, probe, token, target)
		var row setup.ProviderCheck
		switch code {
		case "":
			row = slackCheck(lang, "slack_channel_history", "ok", "channel_valid", member.ID, false)
		case "not_found":
			row = slackCheck(lang, "slack_channel", "error", "channel_missing", member.ID, false)
		case "not_in_channel":
			row = slackCheck(lang, "slack_channel_not_joined", "error", "channel_not_joined", member.ID, false)
			name := subscription.Name
			if name == "" {
				name = target
			}
			botName := withoutSlackSecrets(jsonTextField(identity, "user"), token)
			if botName == "" {
				botName = botID
			}
			row.Context = map[string]any{"channel_id": withoutSlackSecrets(id, token), "channel": withoutSlackSecrets(name, token), "bot_name": botName}
		default:
			row = failedSlackCheck(lang, "slack_access", "bot_failed", member.ID, method, code)
			row.Target = withoutSlackSecrets(target, token)
			return []setup.ProviderCheck{row}
		}
		row.Target = withoutSlackSecrets(target, token)
		rows = append(rows, row)
	}
	return rows
}

func failedSlackCheck(lang, kind, key, member, method, code string) setup.ProviderCheck {
	row := slackCheck(lang, kind, "error", key, member, true)
	detailKey, problem := "api_failed", "SlackApiError"
	if code == "unreachable" {
		detailKey, problem = "api_unreachable", "SlackUnreachableError"
	}
	detail := base.T(lang, "integrations.slack.setup."+detailKey, "method", method, "error", code)
	row.Message = base.T(lang, "integrations.slack.setup."+key, "detail", detail)
	row.Context["error_type"] = problem
	return row
}
