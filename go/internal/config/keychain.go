// Package config ports gb-config: the team, its commands, the configuration
// repository and secrets.
package config

// Keychain holds the key of the encrypted secret store in the OS keychain.
// Only the entry points create the OS one; tests pass configtest's.
// Implementations keep secret data out of their errors, and Create never
// replaces an existing item.
type Keychain interface {
	// Read is the stored key, or found false when there is none.
	Read() (key string, found bool, err error)
	Create(encodedKey string) error
}
