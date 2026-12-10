package keychain

import (
	"errors"

	"github.com/godbus/dbus/v5"
	ss "github.com/zalando/go-keyring/secret_service"
)

const (
	secretsName      = "org.freedesktop.secrets"
	secretsPath      = "/org/freedesktop/secrets"
	secretsInterface = "org.freedesktop.Secret."
)

// OS is the item in the Secret Service of the session bus.
func OS(service, account string) Item {
	return secretServiceItem{service, account, connectSecretService}
}

type dbusSecretService struct{ *ss.SecretService }

func connectSecretService() (secretService, error) {
	s, err := ss.NewSecretService()
	if err != nil {
		return nil, err
	}
	return dbusSecretService{s}, nil
}

func (s dbusSecretService) searchAll(attributes map[string]string) ([]string, []string, error) {
	var unlocked, locked []dbus.ObjectPath
	err := s.Object(secretsName, secretsPath).
		Call(secretsInterface+"Service.SearchItems", 0, attributes).Store(&unlocked, &locked)
	return paths(unlocked), paths(locked), lockedError(err)
}

func (s dbusSecretService) search(collection string, attributes map[string]string) ([]string, error) {
	items, err := s.SearchItems(s.Object(secretsName, dbus.ObjectPath(collection)), attributes)
	return paths(items), lockedError(err)
}

func (s dbusSecretService) locked(collection string) (bool, error) {
	value, err := s.Object(secretsName, dbus.ObjectPath(collection)).
		GetProperty(secretsInterface + "Collection.Locked")
	if err != nil {
		return false, lockedError(err)
	}
	locked, ok := value.Value().(bool)
	if !ok {
		return false, ErrUnavailable
	}
	return locked, nil
}

// unlock fails with ErrLocked when the prompt is dismissed or leaves the
// object locked; ss.Unlock reports those as errors other than D-Bus replies.
func (s dbusSecretService) unlock(path string) error {
	err := s.Unlock(dbus.ObjectPath(path))
	if err != nil && !errors.As(err, new(dbus.Error)) {
		return ErrLocked
	}
	return lockedError(err)
}

func (s dbusSecretService) secret(item string) ([]byte, error) {
	var value []byte
	err := s.inSession(func(session dbus.ObjectPath) error {
		secret, err := s.GetSecret(dbus.ObjectPath(item), session)
		if err == nil {
			value = secret.Value
		}
		return err
	})
	return value, err
}

func (s dbusSecretService) setSecret(item string, value []byte) error {
	return s.inSession(func(session dbus.ObjectPath) error {
		return s.Object(secretsName, dbus.ObjectPath(item)).
			Call(secretsInterface+"Item.SetSecret", 0, plainSecret(session, value)).Err
	})
}

// create creates the item, replacing one with the same attributes.
func (s dbusSecretService) create(collection, label string, attributes map[string]string, value []byte) error {
	return s.inSession(func(session dbus.ObjectPath) error {
		return s.CreateItem(s.Object(secretsName, dbus.ObjectPath(collection)),
			label, attributes, plainSecret(session, value))
	})
}

func (s dbusSecretService) delete(item string) error {
	return lockedError(s.Delete(dbus.ObjectPath(item)))
}

// inSession runs use in a session of its own, which carries secrets unencrypted
// over the local bus.
func (s dbusSecretService) inSession(use func(session dbus.ObjectPath) error) error {
	session, err := s.OpenSession()
	if err != nil {
		return lockedError(err)
	}
	defer s.Close(session)
	return lockedError(use(session.Path()))
}

// plainSecret is the value with keyring's content type.
func plainSecret(session dbus.ObjectPath, value []byte) ss.Secret {
	return ss.Secret{Session: session, Parameters: []byte{}, Value: value, ContentType: "text/plain"}
}

// lockedError keeps whether the Secret Service refused for a lock.
func lockedError(err error) error {
	var reply dbus.Error
	if errors.As(err, &reply) && reply.Name == secretsInterface+"Error.IsLocked" {
		return ErrLocked
	}
	return err
}

func paths(objects []dbus.ObjectPath) []string {
	result := make([]string, len(objects))
	for i, object := range objects {
		result[i] = string(object)
	}
	return result
}
