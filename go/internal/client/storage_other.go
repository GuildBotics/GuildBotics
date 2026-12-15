//go:build !linux && (!darwin || cgo)

package client

// protectStorage has nothing to secure where the runtime's catalog does not
// check the account owning its directories.
func protectStorage(storage, managed, language string) error { return nil }
