package config

// Device-local AI CLI logins, sealed with the secret store's device key and
// bound to a label.

import (
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config/keychain"
)

// CredentialFiles are a login's files by their names relative to the tool's
// state root, never host paths.
type CredentialFiles map[string][]byte

func credentialsAAD(label string) []byte {
	return []byte("guildbotics.agent-credentials.v1\x00" + label)
}

// checkCredentialNames refuses a name that is empty, absolute, or holds a
// backslash, a NUL, a "..", or a leading ".".
func checkCredentialNames(files CredentialFiles) error {
	for name := range files {
		parts := strings.Split(name, "/")
		ok := name != "" && !strings.ContainsAny(name, "\\\x00") && filepath.VolumeName(name) == "" &&
			parts[0] != "" && parts[0] != "." && !slices.Contains(parts, "..")
		if !ok {
			return errors.New("invalid credential file name")
		}
	}
	return nil
}

// lockPath is path with its extension replaced by .lock, as Rust's
// Path::with_extension: a leading dot starts no extension.
func lockPath(path string) string {
	name := filepath.Base(path)
	if dot := strings.LastIndexByte(name, '.'); dot > 0 {
		name = name[:dot]
	}
	return filepath.Join(filepath.Dir(path), name+".lock")
}

// HoldCredentials is the lock that login, refresh and probe hold through
// capture and resealing. Agent turns borrow tokens without it.
func HoldCredentials(path string, timeout time.Duration) (*base.FileLock, error) {
	return base.HoldLock(lockPath(path), timeout)
}

type sealedCredentials struct {
	Version    int    `json:"version"`
	Nonce      string `json:"nonce"`
	Ciphertext string `json:"ciphertext"`
}

// SealCredentials writes files to path, sealed for label, creating the
// device key when there is none.
func SealCredentials(device DeviceKey, path, label string, files CredentialFiles) error {
	if err := checkCredentialNames(files); err != nil {
		return err
	}
	key, err := device.key(true)
	if err != nil {
		return err
	}
	defer clear(key)
	encoded := map[string]any{}
	for name, data := range files {
		encoded[name] = b64.EncodeToString(data)
	}
	text, err := base.CompactJSON(encoded)
	if err != nil {
		return err
	}
	plain := []byte(text)
	defer clear(plain)
	nonce := make([]byte, 12)
	rand.Read(nonce)
	ciphertext := gcm(key).Seal(nil, nonce, plain, credentialsAAD(label))
	record, err := json.Marshal(sealedCredentials{1, b64.EncodeToString(nonce), b64.EncodeToString(ciphertext)})
	if err != nil {
		return err
	}
	return base.AtomicWrite(path, record)
}

// UnsealCredentials is the files sealed at path for label; false when there
// is no file.
func UnsealCredentials(device DeviceKey, path, label string) (CredentialFiles, bool, error) {
	raw, present, err := base.ReadIfPresent(path)
	if err != nil || !present {
		return nil, false, err
	}
	key, err := device.key(false)
	if err != nil {
		return nil, false, err
	}
	defer clear(key)
	value, err := base.ParseJSON(raw)
	if err != nil {
		return nil, false, base.RecordDecodeError("", path, err)
	}
	envelope, _ := value.(map[string]any)
	if envelope["version"] != uint64(1) {
		return nil, false, errors.New("credentials version unsupported")
	}
	text, ok := envelope["nonce"].(string)
	if !ok {
		return nil, false, errors.New("credentials nonce missing")
	}
	nonce, err := b64.DecodeString(text)
	if err != nil || len(nonce) != 12 {
		return nil, false, errors.New("credentials nonce malformed")
	}
	if text, ok = envelope["ciphertext"].(string); !ok {
		return nil, false, errors.New("credentials ciphertext missing")
	}
	ciphertext, err := b64.DecodeString(text)
	if err != nil {
		return nil, false, errors.New("credentials ciphertext malformed")
	}
	plain, err := gcm(key).Open(nil, nonce, ciphertext, credentialsAAD(label))
	if err != nil {
		return nil, false, errors.New("credentials authentication failed")
	}
	defer clear(plain)
	encoded, ok := stringObject(plain)
	if !ok {
		return nil, false, errors.New("credentials payload malformed")
	}
	files := CredentialFiles{}
	for name, text := range encoded {
		if files[name], err = b64.DecodeString(text); err != nil {
			return nil, false, errors.New("credentials payload malformed")
		}
	}
	if err := checkCredentialNames(files); err != nil {
		return nil, false, err
	}
	return files, true, nil
}

// CredentialStatus is what a screen shows of a saved login.
type CredentialStatus struct {
	// State is saved, missing, locked (the keychain is), unavailable (the
	// keychain or the disk refused) or corrupt.
	State        string `json:"state"`
	Saved        bool   `json:"saved"`
	LoginCommand string `json:"login_command"`
}

// CredentialsStatus is the state of the login sealed at path for label.
func CredentialsStatus(device DeviceKey, path, label, loginCommand string) CredentialStatus {
	_, found, err := UnsealCredentials(device, path, label)
	state := "missing"
	var pathError *fs.PathError
	switch {
	case errors.Is(err, keychain.ErrLocked):
		state = "locked"
	case errors.Is(err, keychain.ErrUnavailable) || errors.As(err, &pathError):
		state = "unavailable"
	case err != nil:
		state = "corrupt"
	case found:
		state = "saved"
	}
	return CredentialStatus{state, state == "saved", loginCommand}
}

// Login is the host's in-memory login while a provider may rotate its
// tokens. It holds the lock until Close, through the save; its bytes are
// never lent to an agent turn.
type Login struct {
	device DeviceKey
	path   string
	label  string
	Files  CredentialFiles
	held   *base.FileLock
}

// OpenLogin holds the login's lock and reads what is sealed at path.
func OpenLogin(device DeviceKey, path, label string, timeout time.Duration) (*Login, error) {
	held, err := HoldCredentials(path, timeout)
	if err != nil {
		return nil, err
	}
	files, _, err := UnsealCredentials(device, path, label)
	if err != nil {
		held.Release()
		return nil, err
	}
	if files == nil {
		files = CredentialFiles{}
	}
	return &Login{device, path, label, files, held}, nil
}

// Save seals the login's files.
func (l *Login) Save() error { return SealCredentials(l.device, l.path, l.label, l.Files) }

// JSON is the login's file name as a JSON value.
func (l *Login) JSON(name string) (any, error) {
	data, ok := l.Files[name]
	if !ok {
		return nil, errors.New("credential file missing")
	}
	value, err := base.ParseJSON(data)
	if err != nil {
		return nil, base.RecordDecodeError("", filepath.Join(l.path, name), err)
	}
	return value, nil
}

// Close clears the login's bytes and releases its lock.
func (l *Login) Close() {
	for _, data := range l.Files {
		clear(data)
	}
	l.held.Release()
}
