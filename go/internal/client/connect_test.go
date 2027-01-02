package client

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config/keychain"
	"guildbotics/go/internal/protocol"
)

// `guildbotics open` on a joined machine without the owner or member role
// (no consent credential) asks for the owner role, the only one the screens
// admit, rather than suspecting the forwarding. With the credential, or on the Hub's own machine, which keeps
// the owner's token in its data, a Hub that does not answer is to be checked.
func TestOpenTellsAMissingRoleFromAnUnreachableHub(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	for _, c := range []struct {
		token, key string
		hub        bool
	}{
		{"", "cli.server.role_missing_owner", false},
		{"gbt_0123456789abcdef_fixture", "cli.server.unreachable", false},
		{"", "cli.server.unreachable", true},
	} {
		root := t.TempDir()
		if c.hub {
			credentials := protocol.CredentialsDir(filepath.Join(root, "data"), port)
			if err := os.MkdirAll(credentials, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(credentials, protocol.OwnerTokenFile), []byte("gbt_0123456789abcdef_owner"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		env := map[string]string{base.HomeEnv: root, protocol.PortEnv: strconv.Itoa(port), "LANGUAGE": "en"}
		m := Machine{
			Env: Environment{Lookup: func(name string) (string, bool) { value, ok := env[name]; return value, ok }},
			Keychain: func(service, account string) keychain.Item {
				return readOnlyItem{func() (string, bool, error) { return c.token, c.token != "", nil }}
			},
		}
		if _, err := EntryLink(t.Context(), m); err == nil || err.Error() != base.T("en", c.key) {
			t.Errorf("%+v: %v", c, err)
		}
	}
}

// readOnlyItem is a keychain item that the test only reads.
type readOnlyItem struct {
	read func() (string, bool, error)
}

func (i readOnlyItem) Read() (string, bool, error) { return i.read() }
func (readOnlyItem) Create(string) error           { panic("written") }
func (readOnlyItem) Set(string) error              { panic("written") }
func (readOnlyItem) Delete() error                 { panic("written") }

func keychainMachine(t *testing.T, failure error) Machine {
	t.Helper()
	home := t.TempDir()
	env := map[string]string{base.UserHomeEnv(): home, base.HomeEnv: filepath.Join(home, ".guildbotics"), "LANGUAGE": "ja", protocol.PortEnv: "8765"}
	return Machine{
		Env:          Environment{Cwd: home, Lookup: func(name string) (string, bool) { v, ok := env[name]; return v, ok }},
		runnerTarget: &runnerTarget{os: "darwin"},
		Keychain: func(string, string) keychain.Item {
			return readOnlyItem{func() (string, bool, error) { return "", false, failure }}
		},
	}
}

func TestOpenReportsKeychainFailures(t *testing.T) {
	for _, tc := range []struct {
		failure error
		key     string
	}{
		{keychain.ErrLocked, "cli.server.keychain_locked"},
		{keychain.ErrUnavailable, "cli.server.unreachable"},
	} {
		if _, err := EntryLink(t.Context(), keychainMachine(t, tc.failure)); err == nil || err.Error() != base.T("ja", tc.key) {
			t.Errorf("%v: %v", tc.failure, err)
		}
	}
}
