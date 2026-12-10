// Package keychain keeps one item of the OS keychain where keyring 3.6.3
// kept it for the Rust host: the macOS login keychain, the Windows
// Credential Manager and the Linux Secret Service. Only the entry points
// construct one, with OS; everything else takes it as a value.
package keychain

import "errors"

// The only errors an Item returns. They never carry the backend's text.
var (
	ErrLocked      = errors.New("OS keychain is locked or access is restricted")
	ErrUnavailable = errors.New("OS keychain unavailable")
)

// Item is the keychain item named by a service and an account.
type Item interface {
	// Read is the stored value, or found false when there is none.
	Read() (value string, found bool, err error)
	// Create stores the value; it fails rather than replace an existing item.
	Create(value string) error
	// Set stores the value, replacing the item's.
	Set(value string) error
	// Delete removes the item without reading it; a missing one is no error.
	Delete() error
}

// createAbsent is Create for the backends that cannot add without replacing:
// the device key's file lock keeps another creator out between the two steps.
func createAbsent(item Item, value string) error {
	_, found, err := item.Read()
	if err == nil && found {
		err = ErrUnavailable
	}
	if err != nil {
		return err
	}
	return item.Set(value)
}
