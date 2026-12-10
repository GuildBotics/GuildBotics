package keychain

import "github.com/danieljoos/wincred"

// OS is the item in the Windows Credential Manager.
func OS(service, account string) Item { return windowsItem{service, account, wincredManager{}} }

type wincredManager struct{}

func (wincredManager) read(target string) ([]byte, error) {
	credential, err := wincred.GetGenericCredential(target)
	if err != nil {
		return nil, err
	}
	return credential.CredentialBlob, nil
}

func (wincredManager) write(credential *wincred.GenericCredential) error {
	return credential.Write()
}

func (wincredManager) delete(target string) error {
	return wincred.NewGenericCredential(target).Delete()
}
