// Package configtest holds the stand-ins of config's tests and of the layers
// above it. Only tests import it.
package configtest

import (
	"errors"
	"testing"

	"guildbotics/go/internal/config"
)

var errUntouchable = errors.New("configtest: this test must not use the keychain")

type untouchable struct{ t testing.TB }

// UntouchableKeychain fails the test when the code under test uses it, for
// the paths that must never reach the OS keychain.
func UntouchableKeychain(t testing.TB) config.Keychain { return untouchable{t} }

func (k untouchable) Read() (string, bool, error) {
	k.t.Error("the keychain was read")
	return "", false, errUntouchable
}

func (k untouchable) Create(string) error {
	k.t.Error("the keychain was written")
	return errUntouchable
}
