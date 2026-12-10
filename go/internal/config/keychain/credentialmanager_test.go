package keychain

import (
	"bytes"
	"errors"
	"reflect"
	"syscall"
	"testing"

	"github.com/danieljoos/wincred"
)

// fakeCredentials is a Credential Manager holding one credential, or failing.
type fakeCredentials struct {
	stored *wincred.GenericCredential
	err    error
	writes int
}

func (f *fakeCredentials) read(target string) ([]byte, error) {
	if f.err != nil {
		return nil, f.err
	}
	if f.stored == nil || f.stored.TargetName != target {
		return nil, errorNotFound
	}
	return f.stored.CredentialBlob, nil
}

func (f *fakeCredentials) write(credential *wincred.GenericCredential) error {
	f.writes++
	if f.err != nil {
		return f.err
	}
	f.stored = credential
	return nil
}

func (f *fakeCredentials) delete(target string) error {
	if f.err != nil {
		return f.err
	}
	if f.stored == nil || f.stored.TargetName != target {
		return errorNotFound
	}
	f.stored = nil
	return nil
}

func TestWindowsUsesPythonTargetAndRawUTF8InBothDirections(t *testing.T) {
	t.Parallel()
	credentials := &fakeCredentials{}
	item := windowsItem{"GuildBotics", "agent-environment-credentials", credentials}
	if _, found, err := item.Read(); found || err != nil {
		t.Fatalf("Read of nothing = found %v, %v", found, err)
	}
	if err := item.Create("synthetic-名"); err != nil {
		t.Fatal(err)
	}
	want := wincred.Credential{
		TargetName:     "GuildBotics/utf8/agent-environment-credentials",
		UserName:       "agent-environment-credentials",
		Comment:        "keyring v3.6.3",
		Persist:        wincred.PersistEnterprise,
		CredentialBlob: []byte("synthetic-名"),
	}
	if !reflect.DeepEqual(credentials.stored.Credential, want) {
		t.Fatalf("wrote %+v, want %+v", credentials.stored.Credential, want)
	}
	if value, found, err := item.Read(); value != "synthetic-名" || !found || err != nil {
		t.Fatalf("Read = %q %v %v", value, found, err)
	}
	if err := item.Create("other"); !errors.Is(err, ErrUnavailable) || credentials.writes != 1 {
		t.Fatalf("Create over an item = %v after %d writes", err, credentials.writes)
	}
	if err := item.Set("replaced"); err != nil || !bytes.Equal(credentials.stored.CredentialBlob, []byte("replaced")) {
		t.Fatalf("Set = %v, stored %q", err, credentials.stored.CredentialBlob)
	}
	credentials.stored.CredentialBlob = []byte{0xff}
	if _, _, err := item.Read(); err != ErrUnavailable {
		t.Fatalf("Read of non-UTF-8 = %v", err)
	}
	for range 2 {
		if err := item.Delete(); err != nil {
			t.Fatal(err)
		}
	}
	if credentials.stored != nil {
		t.Fatal("Delete kept the credential")
	} // A service of the Git credential helper keeps its slash in the target.
	git := windowsItem{"GuildBotics/branvil-git-test", "kestrel", credentials}
	if err := git.Set("synthetic"); err != nil || credentials.stored.TargetName != "GuildBotics/branvil-git-test/utf8/kestrel" {
		t.Fatalf("Set = %v, target %q", err, credentials.stored.TargetName)
	}
}

func TestWindowsFailuresAreTypedAndKeepTheBackendTextOut(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		err  error
		want error
	}{
		{errorNoSuchLogonSession, ErrLocked},
		{syscall.Errno(5), ErrUnavailable},
		{errors.New("synthetic-private"), ErrUnavailable},
	} {
		item := windowsItem{"service", "account", &fakeCredentials{err: c.err}}
		_, _, read := item.Read()
		for _, err := range []error{read, item.Create("v"), item.Set("v"), item.Delete()} {
			if err != c.want {
				t.Errorf("%v gave %v, want %v", c.err, err, c.want)
			}
		}
	}
}
