//go:build darwin && cgo && !client_keychain

package keychain

import "testing"

func TestMacOSLockedStatusIsLockedAndOthersUnavailable(t *testing.T) {
	t.Parallel()
	for status, want := range map[int32]error{
		0:      nil,
		-25308: ErrLocked,      // errSecInteractionNotAllowed
		-25291: ErrUnavailable, // errSecNotAvailable
		-25299: ErrUnavailable, // errSecDuplicateItem: Create never replaces
	} {
		if got := macFailure(status); got != want {
			t.Errorf("status %d gave %v, want %v", status, got, want)
		}
	}
}
