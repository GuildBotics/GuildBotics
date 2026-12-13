package config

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
)

func TestMalformedSecretRecordsReportTheirSource(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		file, data, reason string
	}{
		{"config/secrets.yml", "keys: [\n", "Invalid YAML"},
		{"config/secrets.yml", "\xff", "Invalid UTF-8"},
		{"local/secrets.json", "{", "Unexpected end"},
		{"local/secrets.enc.json", `{"version":1,"nonce":"fixture-nonce"}`, "missing field `ciphertext`"},
	} {
		t.Run(tc.file, func(t *testing.T) {
			dir := t.TempDir()
			store, err := NewSecretStore(base.NewSharedWrites(filepath.Join(dir, "identity"), ""), IdentityScope,
				DeviceKey{MachineRoot: dir, Keychain: presentKey{t}})
			if err != nil {
				t.Fatal(err)
			}
			if err := store.Set("FIXTURE", "synthetic"); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(store.root, tc.file)
			if err := os.WriteFile(path, []byte(tc.data), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := store.Values(); err == nil || !strings.Contains(err.Error(), path) ||
				!strings.Contains(err.Error(), tc.reason) || strings.Contains(err.Error(), "fixture-nonce") {
				t.Fatalf("read %s: %v", tc.file, err)
			}
		})
	}
}

// presentKey holds the key [19; 32] and fails the test that creates one.
type presentKey struct{ t *testing.T }

func (presentKey) Read() (string, bool, error) {
	return base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{19}, 32)), true, nil
}

func (k presentKey) Create(string) error {
	k.t.Error("the key must be reused")
	return errors.New("the key exists")
}

func TestEveryInterruptedInitialAndSubsequentWriteKeepsDecryptableNamespace(t *testing.T) {
	t.Parallel()
	for _, subsequent := range []bool{false, true} {
		last := 3
		if subsequent {
			last = 2
		}
		for stopAfter := 1; stopAfter <= last; stopAfter++ {
			dir := t.TempDir()
			store, err := NewSecretStore(base.NewSharedWrites(filepath.Join(dir, "identity"), ""), IdentityScope,
				DeviceKey{MachineRoot: dir, Keychain: presentKey{t}})
			if err != nil {
				t.Fatal(err)
			}
			local := filepath.Join(store.root, "local")
			old := map[string]string{"OLD": "synthetic-old"}
			updated := map[string]string{"OLD": "synthetic-old", "NEW": "synthetic-new"}
			// Capture a real encrypted update, then replay its writes,
			// stopping right after each persisted record.
			if err := store.SetMany(old); err != nil {
				t.Fatal(err)
			}
			id, _, err := ReadStoreID(local)
			if err != nil {
				t.Fatal(err)
			}
			oldCipher, err := os.ReadFile(filepath.Join(local, "secrets.enc.json"))
			if err != nil {
				t.Fatal(err)
			}
			if err := store.SetMany(updated); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(filepath.Join(local, "secrets.enc.json"))
			if err != nil {
				t.Fatal(err)
			}
			var record sealed
			if err := base.DecodeJSON(raw, &record); err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(store.root); err != nil {
				t.Fatal(err)
			}
			atomic := func(path string, data []byte) {
				if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
					t.Fatal(err)
				}
				if err := base.AtomicWrite(path, data); err != nil {
					t.Fatal(err)
				}
			}
			if subsequent {
				atomic(filepath.Join(local, "secrets.json"),
					[]byte(`{"store_id":"`+id+`","schema_version":1,"retained":true}`))
				atomic(filepath.Join(local, "secrets.enc.json"), oldCipher)
				atomic(filepath.Join(store.root, "config", "secrets.yml"), []byte("keys: [OLD]\n"))
			}
			count := 0
			err = persistRecords(store.root, id, record, updated, func(path string, value any) error {
				text, err := base.CompactJSON(value)
				if err != nil {
					return err
				}
				atomic(path, []byte(text))
				if count++; count == stopAfter {
					return errors.New("synthetic interruption")
				}
				return nil
			})
			if err == nil {
				t.Fatal("the interruption was lost")
			}
			if kept, _, err := ReadStoreID(local); err != nil || kept != id {
				t.Errorf("namespace %q %v, want %q", kept, err, id)
			}
			if !subsequent && stopAfter == 1 {
				if values, err := store.Values(); err != nil || len(values) != 0 {
					t.Errorf("after the namespace alone: %v %v", values, err)
				}
				if err := store.Set("RETRY", "synthetic-retry"); err != nil {
					t.Error(err)
				}
			} else {
				_, err := store.Values()
				if complete := stopAfter == last; (err == nil) != complete {
					t.Errorf("subsequent %v, stop after %d: %v", subsequent, stopAfter, err)
				}
				// Restoring the names alone suffices: the ciphertext's AAD
				// namespace is never lost, for either update.
				atomic(filepath.Join(store.root, "config", "secrets.yml"), []byte("keys: [NEW, OLD]\n"))
				if values, err := store.Values(); err != nil || !maps.Equal(values, updated) {
					t.Errorf("restored: %v %v", values, err)
				}
			}
			if subsequent {
				data, err := os.ReadFile(filepath.Join(local, "secrets.json"))
				if err != nil {
					t.Fatal(err)
				}
				value, err := base.ParseJSON(data)
				if err != nil || value.(map[string]any)["retained"] != true {
					t.Errorf("the namespace record was rewritten: %s", data)
				}
			}
		}
	}
}
