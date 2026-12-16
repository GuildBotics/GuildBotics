//go:build !cgo || client_keychain

package keychain

import (
	"errors"

	"github.com/zalando/go-keyring"
)

// The cross-built client uses /usr/bin/security through go-keyring. The
// Keychain caller stays signed by Apple across client updates. Set sends
// the value over stdin, never on the command line.
type securityItem struct{ service, account string }

func OS(service, account string) Item { return securityItem{service, account} }

func (i securityItem) Read() (string, bool, error) {
	value, err := keyring.Get(i.service, i.account)
	if errors.Is(err, keyring.ErrNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, ErrUnavailable
	}
	return value, true, nil
}

func (i securityItem) Create(value string) error { return createAbsent(i, value) }

func (i securityItem) Set(value string) error {
	if keyring.Set(i.service, i.account, value) != nil {
		return ErrUnavailable
	}
	return nil
}

func (i securityItem) Delete() error {
	if err := keyring.Delete(i.service, i.account); err != nil && !errors.Is(err, keyring.ErrNotFound) {
		return ErrUnavailable
	}
	return nil
}
