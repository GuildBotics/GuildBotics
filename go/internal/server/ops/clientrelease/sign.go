package clientrelease

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"errors"
)

const signingKey = "windows_release_signing_seed"

type Vault interface {
	Get(string) (string, bool, error)
	Set(string, string) error
}

// Only the local Hub command may enroll a key. A server with a missing
// or unreadable key must never silently rotate it on a network request.
func PublicKey(v Vault) (ed25519.PublicKey, error) {
	key, err := readKey(v, true)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	return key.Public().(ed25519.PublicKey), nil
}

func readKey(v Vault, create bool) (ed25519.PrivateKey, error) {
	raw, found, err := v.Get(signingKey)
	if err != nil {
		return nil, err
	}
	if !found && create {
		seed := make([]byte, ed25519.SeedSize)
		defer clear(seed)
		rand.Read(seed)
		if err := v.Set(signingKey, hex.EncodeToString(seed)); err != nil {
			return nil, err
		}
		return readKey(v, false)
	}
	seed, err := hex.DecodeString(raw)
	defer clear(seed)
	if !found || err != nil || len(seed) != ed25519.SeedSize {
		return nil, errors.New("invalid release signing key")
	}
	return ed25519.NewKeyFromSeed(seed), nil
}
