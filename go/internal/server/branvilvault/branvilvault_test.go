package branvilvault

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"unicode"
)

// keys is a keychain whose device key a test can take away.
type keys struct {
	mu  sync.Mutex
	key string
}

func (k *keys) Read() (string, bool, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.key, k.key != "", nil
}

func (k *keys) Create(key string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.key = key
	return nil
}

func (k *keys) swap(key string) string {
	k.mu.Lock()
	defer k.mu.Unlock()
	old := k.key
	k.key = key
	return old
}

func TestNamesAreNoMembersAndFailuresNeverFallBackToPlainText(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	keychain := &keys{}
	vault := New(filepath.Join(root, "identity"), filepath.Join(root, "machine"), keychain)
	if err := vault.Set("account_github_0f1e", "secret-1"); err != nil {
		t.Fatal(err)
	}
	if value, found, err := vault.Get("account_github_0f1e"); err != nil || !found || value != "secret-1" {
		t.Errorf("get %q %v %v", value, found, err)
	}
	names, err := vault.store().Keys()
	if err != nil || !slices.Equal(names, []string{"branvil_account_github_0f1e"}) {
		t.Errorf("names %v %v", names, err)
	}
	for _, name := range names {
		if !strings.ContainsFunc(name, unicode.IsLower) {
			t.Errorf("%s could be a member's secret", name)
		}
	}

	// No device key: refused, saying why; nothing written in plain text.
	kept := keychain.swap("")
	if _, _, err := vault.Get("account_github_0f1e"); err == nil || !strings.Contains(err.Error(), "device key missing") {
		t.Errorf("without a key: %v", err)
	}
	if vault.Set("webhook_1a2b", "secret-0") == nil {
		t.Error("set without a key")
	}
	if vault.Delete("account_github_0f1e") == nil {
		t.Error("deleted without a key")
	}
	keychain.swap(kept)
	if value, _, err := vault.Get("account_github_0f1e"); err != nil || value != "secret-1" {
		t.Errorf("with the key back: %q %v", value, err)
	}

	// A corrupted store: refused too.
	sealed := filepath.Join(root, "identity", ".guildbotics", "local", "secrets.enc.json")
	if err := os.WriteFile(sealed, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := vault.Get("account_github_0f1e"); err == nil || !strings.Contains(err.Error(), sealed) ||
		!strings.Contains(err.Error(), "missing field `version`") {
		t.Errorf("corrupted: %v", err)
	}
	if vault.Set("webhook_1a2b", "secret-2") == nil {
		t.Error("set over a corrupted store")
	}
	if vault.Delete("account_github_0f1e") == nil {
		t.Error("deleted from a corrupted store")
	}
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if strings.Contains(string(data), "secret-") {
			t.Errorf("%s holds a secret in plain text", path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
