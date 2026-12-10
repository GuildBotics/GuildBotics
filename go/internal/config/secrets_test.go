package config_test

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/config/configtest"
)

// fakeKeys is a keychain holding at most one key, which it never replaces.
type fakeKeys struct {
	mu          sync.Mutex
	key         *string
	creates     int
	unavailable bool
}

func (k *fakeKeys) Read() (string, bool, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.unavailable {
		return "", false, errors.New("synthetic backend refusal")
	}
	if k.key == nil {
		return "", false, nil
	}
	return *k.key, true, nil
}

func (k *fakeKeys) Create(key string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.key != nil {
		return errors.New("must never replace a key")
	}
	k.key = &key
	k.creates++
	return nil
}

func (k *fakeKeys) set(key *string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.key = key
}

func (k *fakeKeys) createCount() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.creates
}

func keyOf(b byte) *string {
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{b}, 32))
	return &key
}

func secretWrites(root string) *base.SharedWrites {
	return base.NewSharedWrites(filepath.Join(root, "identity"), filepath.Join(root, "workspace"))
}

func secretStore(t *testing.T, root string, writes *base.SharedWrites, keys config.Keychain, scope config.Scope) *config.SecretStore {
	t.Helper()
	store, err := config.NewSecretStore(writes, scope, config.DeviceKey{MachineRoot: filepath.Join(root, "machine"), Keychain: keys})
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func assertNoPlaintext(t *testing.T, root, needle string) {
	t.Helper()
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if bytes.Contains(data, []byte(needle)) {
			t.Errorf("%s holds %q", path, needle)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestReadsFilesWrittenByThePythonKeychainMigration(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("../../../records/golden/secret_migration.json")
	if err != nil {
		t.Fatal(err)
	}
	cases, err := base.ParseJSON(data)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writes := secretWrites(dir)
	keys := &fakeKeys{key: keyOf(19)}
	for _, item := range cases.([]any) {
		c := item.(map[string]any)
		root, scope := writes.Identity, config.IdentityScope
		if c["scope"] == "workspace" {
			root, scope = writes.Workspace, config.WorkspaceScope
		}
		root = filepath.Join(root, ".guildbotics")
		sealed, err := base.CompactJSON(c["sealed"])
		if err != nil {
			t.Fatal(err)
		}
		writeRepoFile(t, filepath.Join(root, "config", "secrets.yml"), c["index"].(string))
		writeRepoFile(t, filepath.Join(root, "local", "secrets.json"), c["local"].(string))
		writeRepoFile(t, filepath.Join(root, "local", "secrets.enc.json"), sealed)
		values, err := secretStore(t, dir, writes, keys, scope).Values()
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]string{}
		for name, value := range c["values"].(map[string]any) {
			want[name] = value.(string)
		}
		if !maps.Equal(values, want) {
			t.Errorf("%s: %v, want %v", c["scope"], values, want)
		}
	}
	if keys.createCount() != 0 {
		t.Error("the Python key was replaced")
	}
}

func TestTwoStoresShareOneImmutableKeyAndPersistOnlyCiphertext(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writes := secretWrites(dir)
	keys := &fakeKeys{}
	identity := secretStore(t, dir, writes, keys, config.IdentityScope)
	workspace := secretStore(t, dir, writes, keys, config.WorkspaceScope)
	if err := identity.Set("TOKEN", "synthetic-test-credential-identity"); err != nil {
		t.Fatal(err)
	}
	if err := workspace.Set("TOKEN", "synthetic-test-credential-workspace"); err != nil {
		t.Fatal(err)
	}
	if value, _, err := identity.Get("TOKEN"); err != nil || value != "synthetic-test-credential-identity" {
		t.Errorf("identity: %q %v", value, err)
	}
	if value, _, err := workspace.Get("TOKEN"); err != nil || value != "synthetic-test-credential-workspace" {
		t.Errorf("workspace: %q %v", value, err)
	}
	if err := workspace.Set("SECOND", "synthetic-test-credential-second"); err != nil {
		t.Fatal(err)
	}
	if names, err := workspace.Keys(); err != nil || !slices.Equal(names, []string{"SECOND", "TOKEN"}) {
		t.Errorf("keys %v %v", names, err)
	}
	if err := workspace.Delete("TOKEN"); err != nil {
		t.Fatal(err)
	}
	if _, found, err := workspace.Get("TOKEN"); err != nil || found {
		t.Errorf("deleted: %v %v", found, err)
	}
	if keys.createCount() != 1 {
		t.Errorf("%d keys created", keys.createCount())
	}
	assertNoPlaintext(t, dir, "synthetic-test-credential")
	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Join(dir, "workspace", ".guildbotics", "local", "secrets.enc.json"))
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("the encrypted file's mode: %v %v", info, err)
		}
	}
}

func TestPythonDeviceKeyIsReusedAndUnavailableKeychainLeavesNoRecords(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// Python stores exactly this base64 encoding of a 32-byte AES key.
	keys := &fakeKeys{key: keyOf(19)}
	store := secretStore(t, dir, secretWrites(dir), keys, config.WorkspaceScope)
	if err := store.Set("KEY", "synthetic-credential"); err != nil {
		t.Fatal(err)
	}
	if keys.createCount() != 0 || *keys.key != *keyOf(19) {
		t.Error("the Python key was not reused")
	}
	sealed := filepath.Join(dir, "workspace", ".guildbotics", "local", "secrets.enc.json")
	before, err := os.ReadFile(sealed)
	if err != nil {
		t.Fatal(err)
	}
	keys.mu.Lock()
	keys.unavailable = true
	keys.mu.Unlock()
	if store.Set("KEY", "synthetic-credential") == nil {
		t.Error("an unavailable keychain wrote")
	}
	if after, _ := os.ReadFile(sealed); !bytes.Equal(after, before) {
		t.Error("the encrypted file changed")
	}
}

func TestUnreadableIndicesAndFailedRecordWriteAreNotAnEmptyStore(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	keys := &fakeKeys{}
	store := secretStore(t, dir, secretWrites(dir), keys, config.WorkspaceScope)
	root := filepath.Join(dir, "workspace", ".guildbotics")
	for _, blocked := range []string{"config/secrets.yml", "local/secrets.json", "local/secrets.enc.json"} {
		path := filepath.Join(root, blocked)
		if err := os.MkdirAll(path, 0o777); err != nil {
			t.Fatal(err)
		}
		if store.Set("KEY", "synthetic-credential") == nil {
			t.Errorf("%s as a directory was written over", blocked)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	if keys.createCount() != 0 {
		t.Error("a key was created")
	}
	assertNoPlaintext(t, dir, "synthetic-credential")
}

func TestUnusableKeysAndFilesStopReadsAndWritesWithoutReplacement(t *testing.T) {
	t.Parallel()
	for _, damage := range []string{
		"missing-key", "bad-key", "wrong-key", "locked", "json", "nonce",
		"ciphertext", "version", "missing-file", "namespace", "index",
	} {
		t.Run(damage, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			keys := &fakeKeys{}
			store := secretStore(t, dir, secretWrites(dir), keys, config.WorkspaceScope)
			if err := store.Set("TOKEN", "synthetic-test-credential"); err != nil {
				t.Fatal(err)
			}
			local := filepath.Join(dir, "workspace", ".guildbotics", "local")
			enc := filepath.Join(local, "secrets.enc.json")
			bad := "bad"
			switch damage {
			case "missing-key":
				keys.set(nil)
			case "bad-key":
				keys.set(&bad)
			case "wrong-key":
				keys.set(keyOf(42))
			case "locked":
				keys.mu.Lock()
				keys.unavailable = true
				keys.mu.Unlock()
			case "json":
				writeRepoFile(t, enc, "broken")
			case "missing-file":
				if err := os.Remove(enc); err != nil {
					t.Fatal(err)
				}
			case "namespace":
				writeRepoFile(t, filepath.Join(local, "secrets.json"), "{}")
			case "index":
				writeRepoFile(t, filepath.Join(dir, "workspace", ".guildbotics", "config", "secrets.yml"), "keys: []\n")
			default:
				data, err := os.ReadFile(enc)
				if err != nil {
					t.Fatal(err)
				}
				value, err := base.ParseJSON(data)
				if err != nil {
					t.Fatal(err)
				}
				record := value.(map[string]any)
				record[damage] = "!bad!"
				if damage == "version" {
					record[damage] = 2
				}
				text, err := base.CompactJSON(record)
				if err != nil {
					t.Fatal(err)
				}
				writeRepoFile(t, enc, text)
			}
			before, beforeErr := os.ReadFile(enc)
			if _, err := store.Values(); err == nil {
				t.Error("read")
			}
			if store.Set("OTHER", "synthetic-test-new-credential") == nil {
				t.Error("written")
			}
			after, afterErr := os.ReadFile(enc)
			if !bytes.Equal(after, before) || (beforeErr == nil) != (afterErr == nil) {
				t.Error("the encrypted file changed")
			}
			if keys.createCount() != 1 {
				t.Errorf("%d keys created", keys.createCount())
			}
		})
	}
}

func TestNamespaceIsAuthenticatedAndCannotBeSwappedBetweenStores(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writes := secretWrites(dir)
	keys := &fakeKeys{}
	one := secretStore(t, dir, writes, keys, config.IdentityScope)
	two := secretStore(t, dir, writes, keys, config.WorkspaceScope)
	if err := one.Set("A", "synthetic-one"); err != nil {
		t.Fatal(err)
	}
	if err := two.Set("A", "synthetic-two"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "identity", ".guildbotics", "local", "secrets.enc.json"))
	if err != nil {
		t.Fatal(err)
	}
	writeRepoFile(t, filepath.Join(dir, "workspace", ".guildbotics", "local", "secrets.enc.json"), string(data))
	if _, err := two.Values(); err == nil || !strings.Contains(err.Error(), "authentication") {
		t.Errorf("a swapped file: %v", err)
	}
}

func TestConcurrentUpdatesKeepEveryKeyAndCreateDeviceKeyOnce(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writes := secretWrites(dir)
	keys := &fakeKeys{}
	scopes := []config.Scope{config.IdentityScope, config.WorkspaceScope}
	var wg sync.WaitGroup
	for n := range 8 {
		store := secretStore(t, dir, writes, keys, scopes[n%2])
		wg.Go(func() {
			if err := store.Set(fmt.Sprintf("KEY_%d", n), "synthetic-value"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	for _, scope := range scopes {
		if names, err := secretStore(t, dir, writes, keys, scope).Keys(); err != nil || len(names) != 4 {
			t.Errorf("scope %d: %v %v", scope, names, err)
		}
	}
	if keys.createCount() != 1 {
		t.Errorf("%d keys created", keys.createCount())
	}
}

func TestPythonWrittenIndicesHaveTheSameNamesAndNamespace(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("../../../records/golden/secrets.json")
	if err != nil {
		t.Fatal(err)
	}
	fixture, err := base.ParseJSON(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range fixture.([]any) {
		c := item.(map[string]any)
		dir := t.TempDir()
		writeRepoFile(t, filepath.Join(dir, "secrets.yml"), c["index"].(string))
		writeRepoFile(t, filepath.Join(dir, "secrets.json"), c["local"].(string))
		names, err := config.ReadSecretIndex(dir)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{}
		for _, name := range c["keys"].([]any) {
			want = append(want, name.(string))
		}
		if !slices.Equal(names, want) {
			t.Errorf("%q: %v, want %v", c["index"], names, want)
		}
		if id, found, err := config.ReadStoreID(dir); err != nil || !found || id != c["store_id"] {
			t.Errorf("store_id %q %v %v", id, found, err)
		}
	}
}

func TestMalformedIndicesAreNeverEmptyAndInvalidKeysNeverReachKeychain(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, text := range []string{"", "null", "[]", "keys: string", "keys: [1]", "keys: []\nvalue: hidden", "keys: ["} {
		writeRepoFile(t, filepath.Join(dir, "secrets.yml"), text)
		if _, err := config.ReadSecretIndex(dir); err == nil {
			t.Errorf("index %q was read", text)
		}
	}
	for _, text := range []string{"", "null", "[]", "{}", `{"store_id":1}`, `{"store_id":""}`} {
		writeRepoFile(t, filepath.Join(dir, "secrets.json"), text)
		if _, _, err := config.ReadStoreID(dir); err == nil {
			t.Errorf("namespace %q was read", text)
		}
	}
	store := secretStore(t, dir, secretWrites(dir), configtest.UntouchableKeychain(t), config.WorkspaceScope)
	for _, key := range []string{"", "bad-key", "名", strings.Repeat("A", 129)} {
		if store.Set(key, "synthetic-value") == nil {
			t.Errorf("key %q was stored", key)
		}
	}
}
