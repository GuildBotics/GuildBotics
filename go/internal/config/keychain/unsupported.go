//go:build !windows && !linux && !(darwin && cgo)

package keychain

// OS is the item in this OS's keychain; this OS has none the host uses.
func OS(service, account string) Item { return unsupported{} }

type unsupported struct{}

func (unsupported) Read() (string, bool, error) { return "", false, ErrUnavailable }
func (unsupported) Create(string) error         { return ErrUnavailable }
func (unsupported) Set(string) error            { return ErrUnavailable }
func (unsupported) Delete() error               { return ErrUnavailable }
