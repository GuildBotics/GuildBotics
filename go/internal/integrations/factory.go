package integrations

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
)

// The factory is the only place a chat provider is chosen; the providers
// stay inside this package.

// Config binds a factory to one roster member.
type Config struct {
	// LocalRoot holds the local provider's files.
	LocalRoot   string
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

// ChatService is the member's chat.
func (f *Factory) ChatService() (ChatService, error) {
	switch f.config.ChatProvider {
	case "local":
		return newLocalChat(f.config.LocalRoot, "local-"+f.config.PersonID, f.config.DisplayName), nil
	case "slack":
		token, err := f.secret("SLACK_BOT_TOKEN")
		if err != nil {
			return nil, err
		}
		appToken, err := f.secret("SLACK_APP_TOKEN")
		if err != nil {
			return nil, err
		}
		return &slackChat{
			api:       newSlackAPI(f.slackBase(), f.config.Transport),
			member:    f.config.PersonID,
			token:     token,
			tokenName: config.PersonSecretName(f.config.PersonID, "SLACK_BOT_TOKEN"),
			appToken:  appToken,
			channels:  map[string]string{},
		}, nil
	}
	return nil, f.unsupported()
}

// ListenerKey names the connection the member's listener uses: members of
// one local root, or with the same Slack app token and base, share it. The
// key holds no secret.
func (f *Factory) ListenerKey() (string, error) {
	switch f.config.ChatProvider {
	case "local":
		return "local:" + f.config.LocalRoot, nil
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
		return newLocalListener(f.config.LocalRoot, activity), nil
	case "slack":
		token, err := f.requiredSecret("SLACK_APP_TOKEN")
		if err != nil {
			return nil, err
		}
		return newSlackListener(token, newSlackAPI(f.slackBase(), f.config.Transport), activity), nil
	}
	return nil, f.unsupported()
}
