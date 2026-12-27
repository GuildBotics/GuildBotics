package integrations

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
)

// The factory is the only place a chat provider is chosen; the providers
// stay inside this package.

// Config binds a factory to one roster member.
type Config struct {
	Identities *ChatIdentities
	// Workspace holds the local provider's files.
	Workspace   string
	PersonID    string
	DisplayName string
	// ChatProvider is "local" or "slack".
	ChatProvider string
	// SlackBaseURL is the Web API's base; empty is Slack's own.
	SlackBaseURL string
	// Transport carries the Web API calls through the proxy the entry gave
	// it. The socket goes through a copy without the proxy when it is an
	// *http.Transport, and through it as it is otherwise (a test's stand-in).
	Transport http.RoundTripper
}

// Factory makes the chat of the member its config names, reading the
// member's secrets from the identity's store. The Hub checked the member
// when the team loaded.
type Factory struct {
	config  Config
	secrets *config.SecretStore
}

func NewFactory(c Config, secrets *config.SecretStore) *Factory {
	return &Factory{c, secrets}
}

// secret is the member's secret name, empty when it is not set. A prefix
// the member shares with another identity withholds it before the store is
// read.
func (f *Factory) secret(name string) (string, error) {
	prefix, err := config.PersonSecretPrefix(f.secrets.IdentityRoot(), f.config.PersonID)
	if conflict, ok := errors.AsType[*config.PrefixConflict](err); ok {
		return "", base.CredentialPrefixConflictError(conflict.PersonID, strings.Join(conflict.Conflicting, ", "))
	} else if err != nil {
		return "", base.ErrServiceFailed
	}
	value, _, err := f.secrets.Get(prefix + name)
	if err != nil {
		return "", base.ErrServiceFailed
	}
	return value, nil
}

func (f *Factory) requiredSecret(name string) (string, error) {
	value, err := f.secret(name)
	if err == nil && value == "" {
		err = base.MissingCredentialError(config.PersonSecretName(f.config.PersonID, name))
	}
	return value, err
}

func (f *Factory) unsupported() error {
	return base.ServiceDiagnostic(base.ServiceUnsupported, "integrations.resources.unsupported",
		map[string]string{"service": "chat_service", "name": f.config.ChatProvider})
}

func (f *Factory) slackBase() string {
	if f.config.SlackBaseURL == "" {
		return slackBaseURL
	}
	return strings.TrimRight(f.config.SlackBaseURL, "/")
}

// ChatAccount resolves a roster entry: an AI member is whom its own
// credentials say, and a person is the account in the settings. "" is a member
// without an account, and an error an outage that hides it.
func (f *Factory) ChatAccount(ctx context.Context, person map[string]any, subscribed bool) (string, error) {
	if person["person_type"] == "agent" && person["is_active"] != true {
		return "", nil
	}
	id, _ := person["person_id"].(string)
	switch f.config.ChatProvider {
	case "local":
		return "local-" + id, nil
	case "slack":
		if person["person_type"] != "agent" {
			fields, _ := person["account_info"].(map[string]any)
			account, _ := fields["slack_user_id"].(string)
			return strings.TrimSpace(account), nil
		}
		peer := *f
		peer.config.PersonID = id
		client, err := peer.slackBot()
		if err == nil {
			if client.token == "" && !subscribed {
				return "", nil
			}
			var identity ChatIdentity
			identity, err = client.botIdentity(ctx)
			if err == nil {
				return identity.UserID, nil
			}
		}
		// Diagnostics retain only the message. Include only classified reasons.
		slog.Warn(fmt.Sprintf("cannot resolve Slack member person_id=%s reason=%s", id, slackIdentityReason(err)))
		if failure, ok := errors.AsType[*slackError](err); ok && slices.Contains([]slackErrorKind{slackUnavailable, slackFailed, slackInvalidResult, slackInvalidJSON}, failure.kind) {
			return "", failure.port()
		}
	}
	return "", nil
}

// ChatService is the member's chat.
func (f *Factory) ChatService() (ChatService, error) {
	switch f.config.ChatProvider {
	case "local":
		return newLocalChat(f.config.Workspace, "local-"+f.config.PersonID, f.config.DisplayName), nil
	case "slack":
		client, err := f.slackBot()
		if err != nil {
			return nil, err
		}
		client.appToken, err = f.secret("SLACK_APP_TOKEN")
		if err != nil {
			return nil, err
		}
		return client, nil
	}
	return nil, f.unsupported()
}

func (f *Factory) slackBot() (*slackChat, error) {
	token, err := f.secret("SLACK_BOT_TOKEN")
	if err != nil {
		return nil, err
	}
	return &slackChat{
		identities: f.config.Identities,
		api:        newSlackAPI(f.slackBase(), f.config.Transport),
		member:     f.config.PersonID,
		token:      token,
		tokenName:  config.PersonSecretName(f.config.PersonID, "SLACK_BOT_TOKEN"),
		channels:   map[string]string{},
	}, nil
}

// ListenerKey names the connection the member's listener uses: members of
// one local root, or with the same Slack app token and base, share it. The
// key holds no secret.
func (f *Factory) ListenerKey() (string, error) {
	switch f.config.ChatProvider {
	case "local":
		return "local:" + f.config.Workspace, nil
	case "slack":
		token, err := f.requiredSecret("SLACK_APP_TOKEN")
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("slack:%x", sha256.Sum256([]byte(f.slackBase()+"\x00"+token))), nil
	}
	return "", f.unsupported()
}

// EventListener is the member's listener; activity is called whenever its
// state or queue changes.
func (f *Factory) EventListener(activity func()) (EventListener, error) {
	switch f.config.ChatProvider {
	case "local":
		return newLocalListener(f.config.Workspace, activity), nil
	case "slack":
		token, err := f.requiredSecret("SLACK_APP_TOKEN")
		if err != nil {
			return nil, err
		}
		return newSlackListener(token, newSlackAPI(f.slackBase(), f.config.Transport), activity), nil
	}
	return nil, f.unsupported()
}
