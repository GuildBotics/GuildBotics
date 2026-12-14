// Package branvilvault keeps Branvil's secrets (members' upstream
// credentials and the webhook's URL) in the identity store: sealed with the
// machine's key like the members' own credentials, never in Branvil's data
// directory and never in plain text.
package branvilvault

import (
	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
)

// Vault is Branvil's vault in the machine's identity store.
type Vault struct {
	identity string
	device   config.DeviceKey
}

// New is the vault of the identity root, whose device key is in keychain
// under the machine root's lock.
func New(identity, machine string, keychain config.Keychain) *Vault {
	return &Vault{identity, config.DeviceKey{MachineRoot: machine, Keychain: keychain}}
}

func (v *Vault) store() *config.SecretStore {
	store, _ := config.NewSecretStore(base.NewSharedWrites(v.identity, ""), config.IdentityScope, v.device)
	return store
}

// key is a Branvil name in the store. A member's secret is <PERSON>_<NAME>
// in capitals, so a name in lower case is never one.
func key(name string) string { return "branvil_" + name }

// Get is the secret name, and whether there is one.
func (v *Vault) Get(name string) (string, bool, error) { return v.store().Get(key(name)) }

// Set stores the secret name.
func (v *Vault) Set(name, value string) error { return v.store().Set(key(name), value) }

// Delete removes the secret name.
func (v *Vault) Delete(name string) error { return v.store().Delete(key(name)) }

// Rename moves only Branvil's names in the shared identity store.
func (v *Vault) Rename(names map[string]string, webhook string) error {
	keys := map[string]string{}
	for old, to := range names {
		keys[key(old)] = key(to)
	}
	return v.store().Rename(keys, key(webhook))
}
