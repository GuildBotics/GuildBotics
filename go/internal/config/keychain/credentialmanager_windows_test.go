package keychain

import (
	"bytes"
	"crypto/rand"
	"os"
	"testing"

	"github.com/danieljoos/wincred"
)

// The real Credential Manager, on CI only, as the Rust test ran.
func TestWindowsConsentAndGitCredentialsRoundTrip(t *testing.T) {
	if os.Getenv("CI") == "" {
		t.Skip("uses the real Credential Manager; runs when CI is set")
	}
	const value = "test-only-value-同意"
	for _, service := range []string{"guildbotics-server-test", "GuildBotics/branvil-git-test"} {
		account := rand.Text()
		item := OS(service, account)
		t.Cleanup(func() { _ = item.Delete() })
		if err := item.Set(value); err != nil {
			t.Fatal(err)
		}
		if got, found, err := item.Read(); got != value || !found || err != nil {
			t.Fatalf("Read = %q %v %v", got, found, err)
		}
		stored, err := wincred.GetGenericCredential(service + "/utf8/" + account)
		if err != nil || !bytes.Equal(stored.CredentialBlob, []byte(value)) {
			t.Fatalf("stored %v, %v", stored, err)
		}
		if err := item.Delete(); err != nil {
			t.Fatal(err)
		}
		if _, found, err := item.Read(); found || err != nil {
			t.Fatalf("Read after Delete = found %v, %v", found, err)
		}
	}
}
