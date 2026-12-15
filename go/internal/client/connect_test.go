package client

import (
	"strings"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config/keychain"
)

func TestALockedKeychainIsReportedAndOtherFailuresMeanNoCredential(t *testing.T) {
	for _, language := range []string{"en", "ja"} {
		_, err := consentClient(t.Context(), 1, language, func() (string, bool, error) { return "", false, keychain.ErrLocked })
		expected := base.T(language, "cli.server.keychain_locked")
		if err == nil || err.Error() != expected || strings.Contains(expected, "cli.server.") || expected == base.T(language, "cli.server.unreachable") {
			t.Fatalf("%s: %v", language, err)
		}
	}
	for _, read := range []func() (string, bool, error){
		func() (string, bool, error) { return "", false, keychain.ErrUnavailable },
		func() (string, bool, error) { return "", false, nil },
	} {
		if _, err := consentClient(t.Context(), 1, "en", read); err == nil || err.Error() != base.T("en", "cli.server.unreachable") {
			t.Fatal(err)
		}
	}
}
