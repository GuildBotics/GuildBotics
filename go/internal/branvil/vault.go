package branvil

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"sync"
)

// Vault is where the service keeps the secrets of other systems it uses:
// members' upstream credentials and the webhook's URL. The process that runs
// the service provides it, and Branvil never writes these values to its data
// directory. Names are [a-z0-9_], at most 64 bytes. Errors say why without
// the value; a vault that cannot keep a value refuses instead of keeping it
// in a weaker place.
type Vault interface {
	Get(name string) (string, bool, error)
	Set(name, value string) error
	Delete(name string) error
}

// MemoryVault keeps values in memory only, for a service whose secrets end
// with it.
type MemoryVault struct {
	mu     sync.Mutex
	values map[string]string
}

// Get is the secret name, and whether there is one.
func (m *MemoryVault) Get(name string) (string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.values[name]
	return v, ok, nil
}

// Set stores the secret name.
func (m *MemoryVault) Set(name, value string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.values == nil {
		m.values = map[string]string{}
	}
	m.values[name] = value
	return nil
}

// Delete removes the secret name.
func (m *MemoryVault) Delete(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.values, name)
	return nil
}

// Secrets are the service's secrets in its vault, under names of its data
// directory: the vault may hold another directory's too.
type Secrets struct {
	Vault Vault
	// place is the data directory's path, as the OS spells it.
	place string
}

// NewSecrets names the secrets of dataDir, an absolute path that exists, by
// its canonical path, so another spelling of it (a trailing separator, a
// symbolic link) finds the same secrets.
func NewSecrets(vault Vault, dataDir string) Secrets {
	dir := filepath.Clean(dataDir)
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	return Secrets{Vault: vault, place: dir}
}

func (s Secrets) name(kind string, parts ...string) string {
	text := []byte(s.place)
	for _, part := range parts {
		text = append(append(text, 0), part...)
	}
	sum := sha256.Sum256(text)
	return kind + "_" + hex.EncodeToString(sum[:])[:32]
}

// Account is the name of a member's credential on a host.
func (s Secrets) Account(member, provider string) string {
	return s.name("account_"+provider, "account", fold(member), provider)
}

// Webhook is the name of the webhook told of automatic publishes.
func (s Secrets) Webhook() string { return s.name("webhook", "webhook") }
