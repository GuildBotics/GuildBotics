package keychain

import (
	"errors"
	"syscall"
	"unicode/utf8"

	"github.com/danieljoos/wincred"
)

// windowsComment is the Comment keyring 3.6.3 gives the credentials it writes.
const windowsComment = "keyring v3.6.3"

const (
	errorNotFound           = syscall.Errno(1168) // ERROR_NOT_FOUND
	errorNoSuchLogonSession = syscall.Errno(1312) // no logon session to hold credentials
)

// credentialManager is the Windows Credential Manager's generic credentials.
type credentialManager interface {
	read(target string) ([]byte, error)
	write(credential *wincred.GenericCredential) error
	delete(target string) error
}

// windowsItem is the generic credential `<service>/utf8/<account>`, the target
// Python's WindowsCredentialManager used, holding the value as raw UTF-8
// rather than keyring's UTF-16 passwords.
type windowsItem struct {
	service, account string
	credentials      credentialManager
}

func (i windowsItem) target() string { return i.service + "/utf8/" + i.account }

func (i windowsItem) Read() (string, bool, error) {
	blob, err := i.credentials.read(i.target())
	switch {
	case errors.Is(err, errorNotFound):
		return "", false, nil
	case err != nil:
		return "", false, windowsFailure(err)
	case !utf8.Valid(blob):
		return "", false, ErrUnavailable
	}
	return string(blob), true, nil
}

func (i windowsItem) Create(value string) error {
	return createAbsent(i, value)
}

func (i windowsItem) Set(value string) error {
	credential := wincred.NewGenericCredential(i.target())
	credential.UserName = i.account
	credential.Comment = windowsComment
	credential.Persist = wincred.PersistEnterprise
	credential.CredentialBlob = []byte(value)
	return windowsFailure(i.credentials.write(credential))
}

func (i windowsItem) Delete() error {
	if err := i.credentials.delete(i.target()); !errors.Is(err, errorNotFound) {
		return windowsFailure(err)
	}
	return nil
}

func windowsFailure(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, errorNoSuchLogonSession):
		return ErrLocked
	}
	return ErrUnavailable
}
