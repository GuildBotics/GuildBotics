package keychain

import (
	"errors"
	"fmt"
	"reflect"
	"testing"
)

// fakeSecretService records the calls a Secret Service receives.
type fakeSecretService struct {
	unlocked, lockedItems, legacy []string
	defaultLocked                 bool
	unlockErr, failure            error
	values                        map[string][]byte
	calls                         []string
}

func (f *fakeSecretService) record(format string, args ...any) error {
	f.calls = append(f.calls, fmt.Sprintf(format, args...))
	return f.failure
}

func (f *fakeSecretService) searchAll(attributes map[string]string) ([]string, []string, error) {
	return f.unlocked, f.lockedItems, f.record("searchAll %v", attributes)
}

func (f *fakeSecretService) search(collection string, attributes map[string]string) ([]string, error) {
	return f.legacy, f.record("search %s %v", collection, attributes)
}

func (f *fakeSecretService) locked(collection string) (bool, error) {
	return f.defaultLocked, f.record("locked %s", collection)
}

func (f *fakeSecretService) unlock(path string) error {
	if err := f.record("unlock %s", path); err != nil {
		return err
	}
	return f.unlockErr
}

func (f *fakeSecretService) secret(item string) ([]byte, error) {
	return f.values[item], f.record("secret %s", item)
}

func (f *fakeSecretService) setSecret(item string, value []byte) error {
	return f.record("setSecret %s %s", item, value)
}

func (f *fakeSecretService) create(collection, label string, attributes map[string]string, value []byte) error {
	return f.record("create %s %q %v %s", collection, label, attributes, value)
}

func (f *fakeSecretService) delete(item string) error {
	return f.record("delete %s", item)
}

func secretServiceOf(f *fakeSecretService) secretServiceItem {
	return secretServiceItem{"GuildBotics", "agent-environment-credentials",
		func() (secretService, error) { return f, nil }}
}

const (
	searchWithTarget = "searchAll map[service:GuildBotics target:default username:agent-environment-credentials]"
	searchLegacy     = "search /org/freedesktop/secrets/aliases/default map[service:GuildBotics username:agent-environment-credentials]"
)

func TestSecretServiceSearchesEveryCollectionThenLegacyItems(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		fake  fakeSecretService
		value string
		found bool
		err   error
		calls []string
	}{
		{"keyring item", fakeSecretService{unlocked: []string{"/item/1"}}, "synthetic", true, nil,
			[]string{searchWithTarget, "secret /item/1"}},
		{"locked item is unlocked", fakeSecretService{lockedItems: []string{"/item/1"}}, "synthetic", true, nil,
			[]string{searchWithTarget, "unlock /item/1", "secret /item/1"}},
		{"refused unlock", fakeSecretService{lockedItems: []string{"/item/1"}, unlockErr: ErrLocked}, "", false, ErrLocked,
			[]string{searchWithTarget, "unlock /item/1"}},
		{"legacy item", fakeSecretService{legacy: []string{"/item/1"}}, "synthetic", true, nil,
			[]string{searchWithTarget, searchLegacy, "secret /item/1"}},
		{"none", fakeSecretService{}, "", false, nil, []string{searchWithTarget, searchLegacy}},
		{"ambiguous", fakeSecretService{unlocked: []string{"/item/1"}, lockedItems: []string{"/item/2"}}, "", false,
			ErrUnavailable, []string{searchWithTarget}},
		{"not UTF-8", fakeSecretService{unlocked: []string{"/item/2"}}, "", false, ErrUnavailable,
			[]string{searchWithTarget, "secret /item/2"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			fake := c.fake
			fake.values = map[string][]byte{"/item/1": []byte("synthetic"), "/item/2": {0xff}}
			value, found, err := secretServiceOf(&fake).Read()
			if value != c.value || found != c.found || err != c.err {
				t.Errorf("Read = %q %v %v, want %q %v %v", value, found, err, c.value, c.found, c.err)
			}
			if !reflect.DeepEqual(fake.calls, c.calls) {
				t.Errorf("calls %q, want %q", fake.calls, c.calls)
			}
		})
	}
}

func TestSecretServiceWritesKeyringItemsAndUnlocksTheDefaultCollection(t *testing.T) {
	t.Parallel()
	create := `create /org/freedesktop/secrets/aliases/default "agent-environment-credentials@GuildBotics:default (keyring v3.6.3)" ` +
		"map[application:rust-keyring service:GuildBotics target:default username:agent-environment-credentials] synthetic"
	lockedDefault := "locked /org/freedesktop/secrets/aliases/default"
	unlockDefault := "unlock /org/freedesktop/secrets/aliases/default"
	for _, c := range []struct {
		name  string
		fake  fakeSecretService
		write func(secretServiceItem) error
		err   error
		calls []string
	}{
		{"create", fakeSecretService{}, func(i secretServiceItem) error { return i.Create("synthetic") }, nil,
			[]string{searchWithTarget, searchLegacy, searchWithTarget, searchLegacy, lockedDefault, create}},
		{"create into a locked collection", fakeSecretService{defaultLocked: true},
			func(i secretServiceItem) error { return i.Set("synthetic") }, nil,
			[]string{searchWithTarget, searchLegacy, lockedDefault, unlockDefault, create}},
		{"collection stays locked", fakeSecretService{defaultLocked: true, unlockErr: ErrLocked},
			func(i secretServiceItem) error { return i.Set("synthetic") }, ErrLocked,
			[]string{searchWithTarget, searchLegacy, lockedDefault, unlockDefault}},
		{"create never replaces", fakeSecretService{unlocked: []string{"/item/1"}},
			func(i secretServiceItem) error { return i.Create("synthetic") }, ErrUnavailable,
			[]string{searchWithTarget, "secret /item/1"}},
		{"set replaces", fakeSecretService{legacy: []string{"/item/1"}},
			func(i secretServiceItem) error { return i.Set("synthetic") }, nil,
			[]string{searchWithTarget, searchLegacy, "setSecret /item/1 synthetic"}},
		{"delete", fakeSecretService{unlocked: []string{"/item/1"}}, secretServiceItem.Delete, nil,
			[]string{searchWithTarget, "delete /item/1"}},
		{"delete nothing", fakeSecretService{}, secretServiceItem.Delete, nil,
			[]string{searchWithTarget, searchLegacy}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			fake := c.fake
			fake.values = map[string][]byte{"/item/1": []byte("stored")}
			if err := c.write(secretServiceOf(&fake)); err != c.err {
				t.Errorf("got %v, want %v", err, c.err)
			}
			if !reflect.DeepEqual(fake.calls, c.calls) {
				t.Errorf("calls %q, want %q", fake.calls, c.calls)
			}
		})
	}
}

func TestSecretServiceFailuresAreTypedAndKeepTheBackendTextOut(t *testing.T) {
	t.Parallel()
	private := errors.New("synthetic-private")
	for _, c := range []struct {
		connect error
		failure error
		want    error
	}{
		{private, nil, ErrUnavailable},
		{nil, private, ErrUnavailable},
		{nil, fmt.Errorf("search: %w", ErrLocked), ErrLocked},
	} {
		fake := &fakeSecretService{failure: c.failure}
		item := secretServiceItem{"service", "account", func() (secretService, error) { return fake, c.connect }}
		_, _, read := item.Read()
		for _, err := range []error{read, item.Create("v"), item.Set("v"), item.Delete()} {
			if err != c.want {
				t.Errorf("connect %v, failure %v gave %v, want %v", c.connect, c.failure, err, c.want)
			}
		}
	}
}
