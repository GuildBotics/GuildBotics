package keychain

import (
	"errors"
	"slices"
	"unicode/utf8"
)

// defaultCollection is the Secret Service's alias of its default collection.
const defaultCollection = "/org/freedesktop/secrets/aliases/default"

// secretService is one connection to the Secret Service. Items and
// collections are D-Bus object paths; a refused unlock is ErrLocked.
type secretService interface {
	// searchAll searches every collection.
	searchAll(attributes map[string]string) (unlocked, locked []string, err error)
	search(collection string, attributes map[string]string) ([]string, error)
	locked(collection string) (bool, error)
	unlock(path string) error
	secret(item string) ([]byte, error)
	setSecret(item string, value []byte) error
	create(collection, label string, attributes map[string]string, value []byte) error
	delete(item string) error
}

// secretServiceItem is the item keyring 3.6.3's secret-service backend
// writes for target "default".
type secretServiceItem struct {
	service, account string
	connect          func() (secretService, error)
}

var errNoItem = errors.New("no matching item")

// attributes are the ones keyring searches by.
func (i secretServiceItem) attributes() map[string]string {
	return map[string]string{"target": "default", "service": i.service, "username": i.account}
}

// find is the one matching item, unlocked. Items older than keyring's target
// attribute are searched for in the default collection without it.
func (i secretServiceItem) find(s secretService) (string, error) {
	attributes := i.attributes()
	unlocked, locked, err := s.searchAll(attributes)
	if err != nil {
		return "", err
	}
	items := slices.Concat(unlocked, locked)
	if len(items) == 0 {
		delete(attributes, "target")
		if items, err = s.search(defaultCollection, attributes); err != nil {
			return "", err
		}
	}
	switch {
	case len(items) == 0:
		return "", errNoItem
	case len(items) > 1:
		return "", ErrUnavailable
	case len(locked) == 1:
		err = s.unlock(items[0])
	}
	return items[0], err
}

func (i secretServiceItem) Read() (string, bool, error) {
	s, err := i.connect()
	if err != nil {
		return "", false, secretServiceFailure(err)
	}
	item, err := i.find(s)
	if errors.Is(err, errNoItem) {
		return "", false, nil
	}
	var value []byte
	if err == nil {
		value, err = s.secret(item)
	}
	if err == nil && !utf8.Valid(value) {
		err = ErrUnavailable
	}
	if err != nil {
		return "", false, secretServiceFailure(err)
	}
	return string(value), true, nil
}

func (i secretServiceItem) Create(value string) error { return createAbsent(i, value) }

// Set replaces the matching item's value, or creates the item in the default
// collection after unlocking it.
func (i secretServiceItem) Set(value string) error {
	s, err := i.connect()
	if err != nil {
		return secretServiceFailure(err)
	}
	item, err := i.find(s)
	switch {
	case err == nil:
		err = s.setSecret(item, []byte(value))
	case errors.Is(err, errNoItem):
		var locked bool
		if locked, err = s.locked(defaultCollection); err == nil && locked {
			err = s.unlock(defaultCollection)
		}
		if err == nil {
			attributes := i.attributes()
			attributes["application"] = "rust-keyring"
			label := i.account + "@" + i.service + ":default (keyring v3.6.3)"
			err = s.create(defaultCollection, label, attributes, []byte(value))
		}
	}
	return secretServiceFailure(err)
}

func (i secretServiceItem) Delete() error {
	s, err := i.connect()
	if err != nil {
		return secretServiceFailure(err)
	}
	item, err := i.find(s)
	switch {
	case errors.Is(err, errNoItem):
		return nil
	case err == nil:
		err = s.delete(item)
	}
	return secretServiceFailure(err)
}

func secretServiceFailure(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrLocked):
		return ErrLocked
	}
	return ErrUnavailable
}
