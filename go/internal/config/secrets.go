package config

// Host-only encrypted secrets. The keychain holds one immutable device key;
// config holds names only. No operation falls back to plain text.
//
// Each root's .guildbotics/local/secrets.enc.json is a version-1 record with
// a base64 nonce (12 bytes) and ciphertext (with the GCM tag). Its plaintext
// is a JSON object of names and string values, and its AAD
// "guildbotics.secrets.v1\x00<store_id>" binds it to local/secrets.json.
// The device key is the Python credential vault's base64 32-byte key. An
// update persists the namespace before the ciphertext, then the names; files
// an interrupted update left disagreeing stop reads rather than lose values.

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"unicode/utf8"

	"github.com/google/uuid"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config/keychain"
)

// OS keychain identifiers for platforms that use the login keychain.
const (
	KeyService = "GuildBotics"
	KeyAccount = "agent-environment-credentials"
)

var b64 = base64.StdEncoding.Strict()

// Keep only sanitized credential diagnostics and the lock state.
func keychainError(err error) error {
	if e, ok := errors.AsType[*keychain.CredentialError](err); ok {
		return e
	}
	if errors.Is(err, keychain.ErrLocked) {
		return keychain.ErrLocked
	}
	return keychain.ErrUnavailable
}

// ErrSecretAuthentication is a store another device key sealed, or one
// changed since.
var ErrSecretAuthentication = errors.New("encrypted secret authentication failed")

// DeviceKey is the machine's key in its keychain; the machine root holds
// the lock its first creation is serialized with.
type DeviceKey struct {
	MachineRoot string
	Keychain    Keychain
}

func (d DeviceKey) read() ([]byte, bool, error) {
	stored, found, err := d.Keychain.Read()
	if err != nil {
		return nil, false, keychainError(err)
	}
	if !found {
		return nil, false, nil
	}
	key, err := b64.DecodeString(stored)
	if err != nil || len(key) != 32 {
		return nil, false, errors.New("device key malformed")
	}
	return key, true, nil
}

// Ensure creates the device key at installation or validates the existing key.
func (d DeviceKey) Ensure() error { _, err := d.key(true); return err }

// key is the device key, created under the machine's lock when create is
// set and there is none.
func (d DeviceKey) key(create bool) ([]byte, error) {
	if key, found, err := d.read(); err != nil || found {
		return key, err
	}
	if !create {
		return nil, errors.New("device key missing")
	}
	lock, err := base.HoldLock(filepath.Join(d.MachineRoot, "data", "agent_environment", "key.lock"), base.SharedWriteTimeout)
	if err != nil {
		return nil, err
	}
	defer lock.Release()
	if key, found, err := d.read(); err != nil || found {
		return key, err
	}
	key := make([]byte, 32)
	rand.Read(key)
	if err := d.Keychain.Create(b64.EncodeToString(key)); err != nil {
		return nil, keychainError(err)
	}
	return key, nil
}

func gcm(key []byte) cipher.AEAD {
	block, err := aes.NewCipher(key)
	if err != nil {
		panic(err) // the key's length is checked
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		panic(err)
	}
	return aead
}

// Scope names the root a secret store belongs to.
type Scope int

const (
	IdentityScope Scope = iota
	WorkspaceScope
)

// SecretStore is one root's secrets. Reads and updates hold the shared
// writes' locks throughout.
type SecretStore struct {
	writes *base.SharedWrites
	root   string // <root>/.guildbotics
	device DeviceKey
}

// NewSecretStore is the store of scope's root; the workspace's needs one
// selected.
func NewSecretStore(writes *base.SharedWrites, scope Scope, device DeviceKey) (*SecretStore, error) {
	root := writes.Identity
	if scope == WorkspaceScope {
		if root = writes.Workspace; root == "" {
			return nil, errNoWorkspace
		}
	}
	return &SecretStore{writes, filepath.Join(root, ".guildbotics"), device}, nil
}

// Secrets is the store of scope's root, under the repository's locks.
func (r *Repository) Secrets(scope Scope, device DeviceKey) *SecretStore {
	store, _ := NewSecretStore(r.writes, scope, device) // the workspace is set
	return store
}

// IdentityRoot is the machine's identity root.
func (s *SecretStore) IdentityRoot() string { return s.writes.Identity }

type sealed struct {
	Version    uint8  `json:"version"`
	Nonce      string `json:"nonce"`
	Ciphertext string `json:"ciphertext"`
}

// readSecretFile is the file name of dir; false when there is none. Links may
// lead only inside dir, and one that leads nowhere is not a missing file.
func readSecretFile(dir, name string) ([]byte, bool, error) {
	path, err := View{dir}.Path(name)
	if err != nil {
		return nil, false, WrapFile(filepath.Join(dir, name), err)
	}
	raw, present, err := base.ReadIfPresent(path)
	if err == nil && !present {
		err = CheckAbsent(path)
	}
	return raw, present, err
}

// ReadSecretIndex reads the names of config's secrets.yml, as Python's YAML
// and this version's JSON write it. A file that is there but invalid is an
// error, never an empty index.
func ReadSecretIndex(config string) ([]string, error) {
	path := filepath.Join(config, "secrets.yml")
	raw, present, err := readSecretFile(config, "secrets.yml")
	if err != nil || !present {
		return []string{}, err
	}
	if !utf8.Valid(raw) {
		reason := errors.New(base.T("", "runtime.decode.invalid_utf8"))
		return nil, base.RecordDecodeError("", path, reason)
	}
	value, err := ParseYAML(string(raw))
	if err != nil {
		return nil, base.RecordDecodeError("", path, err)
	}
	index, ok := value.(map[string]any)
	keys, listed := index["keys"].([]any)
	if !ok || len(index) != 1 || !listed {
		return nil, errors.New("secret index must contain only keys")
	}
	names := make([]string, 0, len(keys))
	for _, key := range keys {
		name, ok := key.(string)
		if !ok {
			return nil, errors.New("secret index must contain names")
		}
		names = append(names, name)
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

// ReadStoreID reads the namespace of local's secrets.json without changing
// it; false when there is no file. Links may lead only inside the
// .guildbotics that holds local.
func ReadStoreID(local string) (string, bool, error) {
	path := filepath.Join(local, "secrets.json")
	raw, present, err := readSecretFile(filepath.Dir(local), filepath.Join(filepath.Base(local), "secrets.json"))
	if err != nil || !present {
		return "", false, err
	}
	value, err := base.ParseJSON(raw)
	if err != nil {
		return "", false, base.RecordDecodeError("", path, err)
	}
	object, _ := value.(map[string]any)
	id, _ := object["store_id"].(string)
	if id == "" {
		return "", false, errors.New("secret namespace missing store_id")
	}
	return id, true, nil
}

// validKey is a secret's name: [A-Za-z0-9_]{1,128}.
func validKey(key string) bool {
	if key == "" || len(key) > 128 {
		return false
	}
	for _, c := range []byte(key) {
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}

func allValid(values map[string]string) bool {
	for key := range values {
		if !validKey(key) {
			return false
		}
	}
	return true
}

func secretsAAD(id string) []byte { return []byte("guildbotics.secrets.v1\x00" + id) }

// load is the store's namespace ("" when there is none) and values.
func (s *SecretStore) load() (string, map[string]string, error) {
	return s.loadRenaming(nil, nil)
}

// Only an interrupted rename may have written the ciphertext but not the index.
func (s *SecretStore) loadRenaming(rename map[string]string, repair *bool) (string, map[string]string, error) {
	names, err := ReadSecretIndex(filepath.Join(s.root, "config"))
	if err != nil {
		return "", nil, err
	}
	id, _, err := ReadStoreID(filepath.Join(s.root, "local"))
	if err != nil {
		return "", nil, err
	}
	sealedFile := filepath.Join("local", "secrets.enc.json")
	path := filepath.Join(s.root, sealedFile)
	raw, present, err := readSecretFile(s.root, sealedFile)
	if err != nil {
		return "", nil, err
	}
	if !present {
		if len(names) > 0 {
			return "", nil, errors.New("encrypted secret file missing; indexed values unavailable")
		}
		return id, map[string]string{}, nil
	}
	if id == "" {
		return "", nil, errors.New("encrypted secret file has no namespace")
	}
	key, err := s.device.key(false)
	if err != nil {
		return "", nil, err
	}
	defer clear(key)
	nonce, ciphertext, err := decodeSealed(raw)
	if err != nil {
		return "", nil, base.RecordDecodeError("", path, err)
	}
	plain, err := gcm(key).Open(nil, nonce, ciphertext, secretsAAD(id))
	if err != nil {
		return "", nil, ErrSecretAuthentication
	}
	defer clear(plain)
	values, ok := stringObject(plain)
	if !ok {
		return "", nil, errors.New("encrypted secret payload malformed")
	}
	if !allValid(values) {
		return "", nil, errors.New("encrypted secret payload has invalid names")
	}
	if !slices.Equal(slices.Sorted(maps.Keys(values)), names) {
		expected := map[string]string{}
		for _, name := range names {
			expected[name] = ""
		}
		if repair == nil || !renameSecrets(expected, rename) || !slices.Equal(slices.Sorted(maps.Keys(values)), slices.Sorted(maps.Keys(expected))) {
			return "", nil, errors.New("secret index and encrypted file disagree")
		}
		*repair = true
	}
	return id, values, nil
}

// CheckSealedSecrets checks the version and encoding of the on-disk envelope.
// A portable backup has no device key for authenticating its ciphertext.
func CheckSealedSecrets(raw []byte) error {
	_, _, err := decodeSealed(raw)
	return err
}

func decodeSealed(raw []byte) (nonce, ciphertext []byte, err error) {
	var record sealed
	if err := base.DecodeJSON(raw, &record, json.RejectUnknownMembers(true)); err != nil {
		return nil, nil, err
	}
	if record.Version != 1 {
		return nil, nil, errors.New("encrypted secret version unsupported")
	}
	nonce, err = b64.DecodeString(record.Nonce)
	if err != nil || len(nonce) != 12 {
		return nil, nil, errors.New("encrypted secret nonce malformed")
	}
	ciphertext, err = b64.DecodeString(record.Ciphertext)
	if err != nil || len(ciphertext) < 16 {
		return nil, nil, errors.New("encrypted secret ciphertext malformed")
	}
	return nonce, ciphertext, nil
}

// stringObject is a JSON object of strings.
func stringObject(data []byte) (map[string]string, bool) {
	value, err := base.ParseJSON(data)
	object, ok := value.(map[string]any)
	if err != nil || !ok {
		return nil, false
	}
	values := make(map[string]string, len(object))
	for key, value := range object {
		text, ok := value.(string)
		if !ok {
			return nil, false
		}
		values[key] = text
	}
	return values, true
}

// Values are all the store's secrets.
func (s *SecretStore) Values() (map[string]string, error) {
	var values map[string]string
	err := s.writes.Transaction(func(*base.Writer) (err error) {
		_, values, err = s.load()
		return err
	})
	return values, err
}

// Keys are the names of the store's secrets, sorted.
func (s *SecretStore) Keys() ([]string, error) {
	values, err := s.Values()
	if err != nil {
		return nil, err
	}
	return slices.Sorted(maps.Keys(values)), nil
}

// Get is the secret key, and whether there is one.
func (s *SecretStore) Get(key string) (string, bool, error) {
	values, err := s.Values()
	value, found := values[key]
	return value, found, err
}

// Set stores one secret.
func (s *SecretStore) Set(key, value string) error {
	return s.SetMany(map[string]string{key: value})
}

// SetMany stores the secrets; a name outside [A-Za-z0-9_]{1,128} is refused
// before the keychain is touched.
func (s *SecretStore) SetMany(values map[string]string) error {
	if !allValid(values) {
		return errors.New("invalid secret key name")
	}
	return s.update(func(current map[string]string) { maps.Copy(current, values) })
}

// Delete removes the secret key.
func (s *SecretStore) Delete(key string) error {
	return s.update(func(current map[string]string) { delete(current, key) })
}

func (s *SecretStore) update(apply func(map[string]string)) error {
	return s.writes.Transaction(func(w *base.Writer) error { return s.UpdateWith(w, apply) })
}

// DeleteManyWith removes keys within the caller's transaction, rewriting
// nothing when none is there.
func (s *SecretStore) DeleteManyWith(w *base.Writer, keys []string) error {
	if err := w.Check(filepath.Join(s.root, "config", "secrets.yml")); err != nil {
		return err
	}
	_, values, err := s.load()
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(keys, func(key string) bool { _, found := values[key]; return found }) {
		return nil
	}
	return s.UpdateWith(w, func(values map[string]string) {
		for _, key := range keys {
			delete(values, key)
		}
	})
}

// UpdateWith changes the store's values within the caller's transaction.
func (s *SecretStore) UpdateWith(w *base.Writer, apply func(map[string]string)) error {
	if err := w.Check(filepath.Join(s.root, "config", "secrets.yml")); err != nil {
		return err
	}
	id, values, err := s.load()
	if err != nil {
		return err
	}
	if id == "" {
		u := uuid.New()
		id = hex.EncodeToString(u[:])
	}
	apply(values)
	return s.save(w, id, values)
}

func (s *SecretStore) save(w *base.Writer, id string, values map[string]string) error {
	if !allValid(values) {
		return errors.New("invalid secret key name")
	}
	key, err := s.device.key(true)
	if err != nil {
		return err
	}
	defer clear(key)
	text, err := base.CompactJSON(stringValues(values))
	if err != nil {
		return err
	}
	plain := []byte(text)
	defer clear(plain)
	nonce := make([]byte, 12)
	rand.Read(nonce)
	// Only ciphertext ever reaches an atomic writer or a temporary file.
	ciphertext := gcm(key).Seal(nil, nonce, plain, secretsAAD(id))
	record := sealed{1, b64.EncodeToString(nonce), b64.EncodeToString(ciphertext)}
	return persistRecords(s.root, id, record, values, w.WriteJSON)
}

func stringValues(values map[string]string) map[string]any {
	object := make(map[string]any, len(values))
	for key, value := range values {
		object[key] = value
	}
	return object
}

// persistRecords keeps an existing namespace, and records a new one before
// any ciphertext bound to it.
func persistRecords(root, id string, record sealed, values map[string]string, write func(string, any) error) error {
	if _, present, err := ReadStoreID(filepath.Join(root, "local")); err != nil {
		return err
	} else if !present {
		namespace := map[string]any{"schema_version": 1, "store_id": id}
		if err := write(filepath.Join(root, "local", "secrets.json"), namespace); err != nil {
			return err
		}
	}
	if err := write(filepath.Join(root, "local", "secrets.enc.json"), record); err != nil {
		return err
	}
	return writeIndex(root, values, write)
}

func writeIndex(root string, values map[string]string, write func(string, any) error) error {
	// JSON is a YAML subset that quotes every name unambiguously.
	names := []any{}
	for _, name := range slices.Sorted(maps.Keys(values)) {
		names = append(names, name)
	}
	return write(filepath.Join(root, "config", "secrets.yml"), map[string]any{"keys": names})
}

// ErrSecretConflict prevents a rename from overwriting another value.
var ErrSecretConflict = errors.New("conflicting secret names")

// ErrSecretMissing indicates that neither name of a required value exists.
var ErrSecretMissing = errors.New("missing secret")

// Rename moves disjoint names together under the shared write lock.
// Optional names can be absent at both locations.
func (s *SecretStore) Rename(names map[string]string, optional ...string) error {
	return s.writes.Transaction(func(w *base.Writer) error {
		var repair bool
		id, values, err := s.loadRenaming(names, &repair)
		if err != nil {
			return err
		}
		for old, to := range names {
			value, source := values[old]
			other, target := values[to]
			if source && target && value != other {
				return ErrSecretConflict
			}
			if !source && !target && !slices.Contains(optional, old) {
				return ErrSecretMissing
			}
		}
		if repair {
			return writeIndex(s.root, values, w.WriteJSON)
		}
		if !renameSecrets(values, names) {
			return nil
		}
		return s.save(w, id, values)
	})
}

func renameSecrets(values, names map[string]string) bool {
	changed := false
	for old, to := range names {
		if value, ok := values[old]; ok && old != to {
			values[to] = value
			delete(values, old)
			changed = true
		}
	}
	return changed
}
