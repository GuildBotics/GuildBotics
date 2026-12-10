package integrations_test

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"guildbotics/go/internal/config/configtest"
	"guildbotics/go/internal/integrations"
)

// A member reads only the secrets under its own prefix, and a prefix that
// another stored identity shares is withheld before any secret is read.
func TestMemberScopedSecretsAndCollisionWithholding(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	store := secretStore(t, root, &memoryKeychain{})
	if err := store.SetMany(map[string]string{"SLACK_APP_TOKEN": "unscoped-test-value",
		"ALICE_SLACK_APP_TOKEN": "alice-test-value", "BOB_SLACK_APP_TOKEN": "bob-test-value"}); err != nil {
		t.Fatal(err)
	}
	key := func(person string) (string, error) {
		return integrations.NewFactory(integrations.Config{PersonID: person, ChatProvider: "slack"}, store).ListenerKey()
	}
	alice, err := key("alice")
	if err != nil || strings.Contains(alice, "test-value") {
		t.Fatalf("alice's key %q, %v", alice, err)
	}
	if bob, err := key("bob"); err != nil || bob == alice {
		t.Errorf("bob's key %q, %v, alice's %q", bob, err, alice)
	}
	if _, err := key("nobody"); serviceError(t, err).Key() != "integrations.resources.missing_credential" {
		t.Errorf("a member without a token: %v", err)
	}

	if err := store.Set("ALICE_BOB_SLACK_APP_TOKEN", "collision-test-value"); err != nil {
		t.Fatal(err)
	}
	member := filepath.Join(root, "identity", ".guildbotics", "config", "team", "members", "alice_bob")
	// A leftover directory, or one with only member.yml or a directory as
	// identity.yml, is not a stored identity.
	for _, leftover := range []func() error{
		func() error { return os.MkdirAll(member, 0o755) },
		func() error { return os.WriteFile(filepath.Join(member, "member.yml"), []byte("{}"), 0o644) },
		func() error { return os.Mkdir(filepath.Join(member, "identity.yml"), 0o755) },
	} {
		if err := leftover(); err != nil {
			t.Fatal(err)
		}
		if _, err := key("alice-bob"); err != nil {
			t.Errorf("a leftover withholds the key: %v", err)
		}
	}
	if err := os.Remove(filepath.Join(member, "identity.yml")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(member, "identity.yml"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = key("alice-bob")
	if got := serviceError(t, err); got.Key() != "integrations.resources.credential_prefix_conflict" ||
		!maps.Equal(got.Args(), map[string]string{"member": "alice-bob", "conflicting_member": "alice_bob"}) {
		t.Errorf("collision: %v %v", got, got.Args())
	}
	if strings.Contains(err.Error(), "test-value") {
		t.Errorf("the error shows a secret: %v", err)
	}
	// The collision is found before the store is read: a store whose
	// keychain must not be touched answers the same.
	untouchable := secretStore(t, root, configtest.UntouchableKeychain(t))
	_, refused := integrations.NewFactory(integrations.Config{PersonID: "alice-bob", ChatProvider: "slack"},
		untouchable).ListenerKey()
	if serviceError(t, refused).Key() != "integrations.resources.credential_prefix_conflict" {
		t.Errorf("collision before the store is read: %v", refused)
	}
}

// Members with the same app token and base share one Socket Mode
// connection; the key ignores trailing slashes of the base.
func TestSlackSharedConnectionsBaseAndRequiredTokenPopulation(t *testing.T) {
	t.Parallel()
	store := secretStore(t, t.TempDir(), &memoryKeychain{})
	key := func(person, base string) (string, error) {
		return integrations.NewFactory(integrations.Config{PersonID: person, ChatProvider: "slack",
			SlackBaseURL: base}, store).ListenerKey()
	}
	_, err := key("alice", "")
	if got := serviceError(t, err); !maps.Equal(got.Args(), map[string]string{"name": "ALICE_SLACK_APP_TOKEN"}) {
		t.Errorf("missing token: %v %v", got, got.Args())
	}
	if err := store.SetMany(map[string]string{"ALICE_SLACK_APP_TOKEN": "synthetic-shared",
		"BOB_SLACK_APP_TOKEN": "synthetic-shared"}); err != nil {
		t.Fatal(err)
	}
	shared, _ := key("alice", "")
	for _, c := range []struct {
		person, base string
		same         bool
	}{
		{"bob", "", true},
		{"alice", "https://slack.com/api///", true},
		{"alice", "https://other.invalid/api", false},
	} {
		if got, err := key(c.person, c.base); err != nil || (got == shared) != c.same {
			t.Errorf("%s at %q: key %q, %v; shared %q", c.person, c.base, got, err, shared)
		}
	}
}
