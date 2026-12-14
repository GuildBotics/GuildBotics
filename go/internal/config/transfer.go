package config

import (
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"hash"

	"guildbotics/go/internal/base"
)

// TransferKey derives a dedicated agreement key without exporting the device key.
func (d DeviceKey) TransferKey() (*ecdh.PrivateKey, error) {
	key, err := d.key(false)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	seed, err := hkdf.Key(sha256.New, key, nil, "guildbotics.transfer.x25519.v1", 32)
	if err != nil {
		return nil, err
	}
	defer clear(seed)
	return ecdh.X25519().NewPrivateKey(seed)
}

type transferChain string

func (k transferChain) Read() (string, bool, error) { return string(k), true, nil }
func (k transferChain) Create(string) error         { return errors.ErrUnsupported }

// Transfer derives independent keys for the sealed stores and the tree MAC.
func Transfer(local *ecdh.PrivateKey, peer string) (DeviceKey, hash.Hash, error) {
	raw, err := hex.DecodeString(peer)
	if err != nil {
		return DeviceKey{}, nil, err
	}
	public, err := ecdh.X25519().NewPublicKey(raw)
	if err != nil {
		return DeviceKey{}, nil, err
	}
	shared, err := local.ECDH(public)
	if err != nil {
		return DeviceKey{}, nil, err
	}
	defer clear(shared)
	keys, err := hkdf.Key(sha256.New, shared, nil, "guildbotics.transfer.v1", 64)
	if err != nil {
		return DeviceKey{}, nil, err
	}
	defer clear(keys)
	return DeviceKey{Keychain: transferChain(b64.EncodeToString(keys[:32]))}, hmac.New(sha256.New, keys[32:]), nil
}

// Reseal rewrites only an offline copy, preserving its namespace and names.
func (s *SecretStore) Reseal(next DeviceKey) error {
	return s.writes.Transaction(func(w *base.Writer) error {
		id, values, err := s.load()
		if err != nil || id == "" {
			return err
		}
		copy := *s
		copy.device = next
		return copy.save(w, id, values)
	})
}
