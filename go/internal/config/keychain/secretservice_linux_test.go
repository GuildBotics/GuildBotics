package keychain

import (
	"errors"
	"fmt"
	"testing"

	"github.com/godbus/dbus/v5"
)

func TestSecretServiceLockedRepliesAreLocked(t *testing.T) {
	t.Parallel()
	locked := dbus.Error{Name: "org.freedesktop.Secret.Error.IsLocked", Body: []any{"synthetic-private"}}
	other := dbus.Error{Name: "org.freedesktop.DBus.Error.ServiceUnknown", Body: []any{"synthetic-private"}}
	for _, c := range []struct {
		err, want error
	}{
		{locked, ErrLocked},
		{fmt.Errorf("call: %w", locked), ErrLocked},
		{other, ErrUnavailable},
		{errors.New("synthetic-private"), ErrUnavailable},
	} {
		if got := secretServiceFailure(lockedError(c.err)); got != c.want {
			t.Errorf("%v gave %v, want %v", c.err, got, c.want)
		}
	}
}
