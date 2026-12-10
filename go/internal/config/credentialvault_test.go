package config_test

import (
	"bytes"
	"encoding/base64"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/config/keychain"
)

// loginKeys is a keychain answering read with key and err; it fails the
// test that creates a key.
type loginKeys struct {
	t   *testing.T
	key string
	err error
}

func (k loginKeys) Read() (string, bool, error) { return k.key, k.key != "", k.err }

func (k loginKeys) Create(string) error {
	if k.err == nil {
		k.t.Error("a key was created")
	}
	return k.err
}

func savedKey(t *testing.T) config.DeviceKey {
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{13}, 32))
	return config.DeviceKey{MachineRoot: t.TempDir(), Keychain: loginKeys{t: t, key: key}}
}

func sameFiles(a, b config.CredentialFiles) bool { return maps.EqualFunc(a, b, bytes.Equal) }

func TestSealedFilesAreBoundToLabelAndCorruptionNeverFallsBack(t *testing.T) {
	t.Parallel()
	device := savedKey(t)
	path := filepath.Join(t.TempDir(), "credentials.json")
	if _, found, err := config.UnsealCredentials(device, path, "tool/account/format"); err != nil || found {
		t.Fatalf("nothing sealed: %v %v", found, err)
	}
	files := config.CredentialFiles{"auth.json": []byte("synthetic credential")}
	if err := config.SealCredentials(device, path, "tool/account/format", files); err != nil {
		t.Fatal(err)
	}
	if got, found, err := config.UnsealCredentials(device, path, "tool/account/format"); err != nil || !found || !sameFiles(got, files) {
		t.Errorf("unsealed %v %v %v", got, found, err)
	}
	if _, _, err := config.UnsealCredentials(device, path, "another/account/format"); err == nil {
		t.Error("another label unsealed the files")
	}
	raw, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(raw), "synthetic") {
		t.Errorf("sealed file %s %v", raw, err)
	}
	if !strings.HasPrefix(string(raw), `{"version":1,"nonce":"`) || strings.Contains(string(raw), "\n") {
		t.Errorf("the envelope is not compact JSON in its order: %s", raw)
	}
	writeRepoFile(t, path, "broken")
	if _, _, err := config.UnsealCredentials(device, path, "tool/account/format"); err == nil {
		t.Error("a broken file was read")
	}
	for _, name := range []string{"../auth", "/auth", "./auth", "a\\b", "a\x00b", ""} {
		if config.SealCredentials(device, path, "tool", config.CredentialFiles{name: nil}) == nil {
			t.Errorf("%q was sealed", name)
		}
	}
}

func TestMissingOrRefusedKeysNeverReplaceSavedCredentials(t *testing.T) {
	t.Parallel()
	device := savedKey(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "login.sealed")
	files := config.CredentialFiles{"auth.json": []byte("synthetic")}
	if err := config.SealCredentials(device, path, "tool", files); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		err   error
		state string
	}{
		{nil, "corrupt"}, // no key at all
		{errors.New("synthetic backend refusal"), "unavailable"},
		{keychain.ErrLocked, "locked"},
	} {
		unavailable := config.DeviceKey{MachineRoot: dir, Keychain: loginKeys{t: t, err: c.err}}
		if _, _, err := config.UnsealCredentials(unavailable, path, "tool"); err == nil {
			t.Errorf("%s: unsealed", c.state)
		}
		status := config.CredentialsStatus(unavailable, path, "tool", "login tool")
		if status != (config.CredentialStatus{State: c.state, LoginCommand: "login tool"}) {
			t.Errorf("%s: %+v", c.state, status)
		}
		if c.err != nil && config.SealCredentials(unavailable, path, "tool", config.CredentialFiles{}) == nil {
			t.Errorf("%s: sealed", c.state)
		}
		if after, _ := os.ReadFile(path); !bytes.Equal(after, before) {
			t.Errorf("%s: the saved login changed", c.state)
		}
	}
	other := filepath.Join(dir, "other", "login.sealed")
	if err := config.SealCredentials(device, other, "other", files); err != nil {
		t.Fatal(err)
	}
	if got, _, err := config.UnsealCredentials(device, other, "other"); err != nil || !sameFiles(got, files) {
		t.Errorf("other: %v %v", got, err)
	}
	if status := config.CredentialsStatus(device, other, "other", "login other"); !status.Saved || status.State != "saved" {
		t.Errorf("saved status %+v", status)
	}
}

func TestMalformedEnvelopesAndUnwritableRecordsAreReportedWithoutPlaintext(t *testing.T) {
	t.Parallel()
	device := savedKey(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "login.sealed")
	files := config.CredentialFiles{"auth.json": []byte("synthetic-private")}
	if err := config.SealCredentials(device, path, "tool", files); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for field, bad := range map[string]any{"version": 2, "nonce": "invalid", "ciphertext": "AAAA"} {
		value, err := base.ParseJSON(raw)
		if err != nil {
			t.Fatal(err)
		}
		value.(map[string]any)[field] = bad
		text, err := base.CompactJSON(value)
		if err != nil {
			t.Fatal(err)
		}
		writeRepoFile(t, path, text)
		if _, _, err := config.UnsealCredentials(device, path, "tool"); err == nil {
			t.Errorf("%s: unsealed", field)
		}
		if status := config.CredentialsStatus(device, path, "tool", "login tool"); status.State != "corrupt" {
			t.Errorf("%s: %+v", field, status)
		}
	}
	blocked := filepath.Join(dir, "blocked")
	writeRepoFile(t, blocked, "not a directory")
	if config.SealCredentials(device, filepath.Join(blocked, "login.sealed"), "tool", files) == nil {
		t.Error("sealed under a file")
	}
	if data, _ := os.ReadFile(blocked); string(data) != "not a directory" {
		t.Errorf("the file in the way changed: %s", data)
	}
}

func TestVaultLockExcludesThreadsAndReleasesAfterErrors(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "login.sealed")
	held, err := config.HoldCredentials(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	contended := make(chan error)
	go func() {
		_, err := config.HoldCredentials(path, 0)
		contended <- err
	}()
	var timeout *base.LockTimeoutError
	if err := <-contended; !errors.As(err, &timeout) {
		t.Errorf("another holder: %v", err)
	}
	held.Release()
	if held, err = config.HoldCredentials(path, 0); err != nil {
		t.Fatal(err)
	}
	held.Release()
	lock := filepath.Join(dir, "login.lock")
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(lock, 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := config.HoldCredentials(path, 0); err == nil {
		t.Error("a directory was locked")
	}
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if held, err = config.HoldCredentials(path, 0); err != nil {
		t.Fatal(err)
	}
	held.Release()
}
