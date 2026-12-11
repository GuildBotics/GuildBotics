package setup

import (
	"errors"
	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
)

// ProviderCheck is a setup observation used by the workspace diagnostics.
type ProviderCheck struct {
	Section    string         `json:"section"`
	Code       string         `json:"code"`
	Status     string         `json:"status"`
	Message    string         `json:"message"`
	Target     string         `json:"target"`
	Person     string         `json:"person_id"`
	Context    map[string]any `json:"context"`
	Credential bool           `json:"credential"`
}

// SlackCredentialChecks describes the credentials required by enabled chat
// subscriptions. Reading the store and probing Slack are separate operations.
func SlackCredentialChecks(member SlackMember, lang string) []ProviderCheck {
	out := []ProviderCheck{}
	if member.Human || len(member.Channels) == 0 {
		return out
	}
	for _, name := range []string{SlackBotToken, SlackAppToken} {
		target := config.PersonSecretName(member.ID, name)
		status, key := "error", "setup.provider_unconfigured"
		if member.Secrets[name] != "" {
			status, key = "ok", "setup.provider_configured"
		}
		out = append(out, ProviderCheck{
			Section: "slack", Code: "slack_credential", Status: status, Message: base.T(lang, key, "target", target),
			Target: target, Context: map[string]any{"person_id": member.ID, "key": name},
		})
	}
	return out
}

// DiagnosticMember adds the same stored credentials used by setup. An
// unavailable credential vault leaves the diagnostic free to report missing
// credentials, while a configuration error still refuses the read.
func (s Setup) DiagnosticMember(member SlackMember) (SlackMember, error) {
	values, err := s.MemberSecrets(member.ID)
	if _, unavailable := errors.AsType[*SecretsUnavailable](err); unavailable {
		if _, busy := errors.AsType[*base.SharedWriteBusyError](err); !busy {
			err = nil
		}
	}
	member.Secrets = values
	return member, err
}
