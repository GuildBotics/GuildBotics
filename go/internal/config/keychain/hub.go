package keychain

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"

	"guildbotics/go/internal/base"
)

// HubCredential is a user-scoped systemd credential. Only installation can
// initialize a missing file. A normal read must never replace a lost key.
type HubCredential struct {
	Root, Language, Name string
	Program, Directory   string
	Env                  []string
	Install              bool
}

const (
	Device = "guildbotics-device"
	Git    = "guildbotics-git"
)

type CredentialError struct{ message string }

func (e *CredentialError) Error() string { return e.message }
func (e *CredentialError) Unwrap() error { return ErrUnavailable }

func (c HubCredential) failure(reason string) error {
	return &CredentialError{base.T(c.Language, "cli.server.hub_credential_"+reason, "name", c.Name)}
}

func (c HubCredential) path() string { return filepath.Join(c.Root, "hub", c.Name+".cred") }

func (c HubCredential) transform(action string, input []byte) ([]byte, error) {
	if !filepath.IsAbs(c.Program) {
		return nil, c.failure("unsupported")
	}
	args := []string{"--user", action, "--name=" + c.Name}
	if action == "encrypt" {
		args = append(args, "--with-key=host+tpm2")
	}
	cmd := base.Command(context.Background(), c.Program, append(args, "-", "-"), c.Env, "/")
	cmd.Stdin = bytes.NewReader(input)
	var out bytes.Buffer
	cmd.Stdout = &out
	// Never include process output in diagnostics, including on early exit.
	if err := cmd.Run(); err != nil || out.Len() == 0 {
		if base.Command(context.Background(), c.Program, []string{"--user", "--version"}, c.Env, "/").Run() != nil {
			return nil, c.failure("unsupported")
		}
		return nil, c.failure(action)
	}
	return out.Bytes(), nil
}

func (c HubCredential) Read() (string, bool, error) {
	if dir := c.Directory; dir != "" && !c.Install {
		value, err := os.ReadFile(filepath.Join(dir, c.Name))
		if err != nil || len(value) == 0 {
			return "", false, c.failure("missing")
		}
		return string(value), true, nil
	}
	return c.disk()
}

func (c HubCredential) disk() (string, bool, error) {
	ciphertext, err := os.ReadFile(c.path())
	if errors.Is(err, os.ErrNotExist) && c.Install {
		return "", false, nil
	}
	if err != nil {
		return "", false, c.failure("missing")
	}
	plain, err := c.transform("decrypt", ciphertext)
	return string(plain), err == nil, err
}

// Create runs under the machine's device key lock.
func (c HubCredential) Create(value string) error {
	if !c.Install {
		return c.failure("missing")
	}
	if _, found, err := c.disk(); err != nil || found {
		if err != nil {
			return err
		}
		return ErrUnavailable
	}
	return c.write([]byte(value))
}

func (c HubCredential) write(data []byte) error {
	encrypted, err := c.transform("encrypt", data)
	if err != nil {
		return err
	}
	if base.AtomicWrite(c.path(), encrypted) != nil {
		return c.failure("encrypt")
	}
	return nil
}

// GitTokens reads the unit snapshot first. On a cache miss acquire
// rechecks the live file under branvil-git.lock before issuing a token.
func (c HubCredential) GitTokens(live bool) (map[string]string, error) {
	read := c.Read
	if live {
		read = c.disk
	}
	value, found, err := read()
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, c.Create("{}")
	}
	var tokens map[string]string
	if json.Unmarshal([]byte(value), &tokens) != nil || tokens == nil {
		return nil, c.failure("decrypt")
	}
	return tokens, nil
}

func (c HubCredential) SaveGitTokens(tokens map[string]string) error {
	data, err := json.Marshal(tokens)
	if err != nil {
		return c.failure("encrypt")
	}
	return c.write(data)
}
