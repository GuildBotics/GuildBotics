package integrations_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/integrations"
	"guildbotics/go/internal/integrations/slacktest"
)

// memoryKeychain holds the device key in memory.
type memoryKeychain struct {
	mu  sync.Mutex
	key string
}

func (k *memoryKeychain) Read() (string, bool, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.key, k.key != "", nil
}

func (k *memoryKeychain) Create(key string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.key = key
	return nil
}

// secretStore is the identity store under root, its device key in keychain.
func secretStore(t *testing.T, root string, keychain config.Keychain) *config.SecretStore {
	t.Helper()
	writes := base.NewSharedWrites(filepath.Join(root, "identity"), "")
	store, err := config.NewSecretStore(writes, config.IdentityScope,
		config.DeviceKey{MachineRoot: filepath.Join(root, "machine"), Keychain: keychain})
	if err != nil {
		t.Fatal(err)
	}
	return store
}

// localChat is the local chat of a member under root.
func localChat(t *testing.T, root string) integrations.ChatService {
	t.Helper()
	chat, err := integrations.NewFactory(integrations.Config{LocalRoot: root, PersonID: "alice",
		DisplayName: "Alice", ChatProvider: "local"}, nil).ChatService()
	if err != nil {
		t.Fatal(err)
	}
	return chat
}

// slackFactory is alice's Slack factory, reaching double with secrets set.
func slackFactory(t *testing.T, double *slacktest.Double, secrets map[string]string) *integrations.Factory {
	t.Helper()
	store := secretStore(t, t.TempDir(), &memoryKeychain{})
	if err := store.SetMany(secrets); err != nil {
		t.Fatal(err)
	}
	return integrations.NewFactory(integrations.Config{PersonID: "alice", ChatProvider: "slack",
		SlackBaseURL: slacktest.Base, Transport: double.Transport}, store)
}

// slackChat is alice's Slack chat with both tokens set.
func slackChat(t *testing.T, double *slacktest.Double) integrations.ChatService {
	t.Helper()
	chat, err := slackFactory(t, double, map[string]string{
		"ALICE_SLACK_BOT_TOKEN": "synthetic-bot", "ALICE_SLACK_APP_TOKEN": "synthetic-app"}).ChatService()
	if err != nil {
		t.Fatal(err)
	}
	return chat
}

// slackListener is alice's Socket Mode listener, stopped when the test ends.
func slackListener(t *testing.T, double *slacktest.Double) integrations.EventListener {
	t.Helper()
	listener, err := slackFactory(t, double, map[string]string{"ALICE_SLACK_APP_TOKEN": "synthetic-app"}).
		EventListener(func() {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Stop(context.Background()) })
	return listener
}

// serviceError is err as a service error, failing the test otherwise.
func serviceError(t *testing.T, err error) *base.ServiceError {
	t.Helper()
	failure, ok := errors.AsType[*base.ServiceError](err)
	if !ok {
		t.Fatalf("error %v is not a service error", err)
	}
	return failure
}
