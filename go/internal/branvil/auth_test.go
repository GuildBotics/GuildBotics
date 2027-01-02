package branvil

import (
	"net/http"
	"path/filepath"
	"testing"

	"guildbotics/go/internal/branvil/store"
)

func openStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "t.db"), 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// ownerHost is a host whose owner token is token and whose session is
// never live.
type ownerHost string

func (h ownerHost) CheckSession(string, *string) (string, error) { return "", ErrUnauthorized }
func (h ownerHost) OwnerToken(token string) bool                 { return token == string(h) }
func (ownerHost) RunnerClient(http.ResponseWriter, *http.Request, string, bool) {
	panic("this fixture does not serve client releases")
}

func TestASessionNeedsAHostAndBearerTokensDoNotFallBack(t *testing.T) {
	t.Parallel()
	s := openStore(t)
	if err := s.Write(func(w *store.Writer) error {
		_, err := InsertMember(w, NewMember{Name: "fixture-owner", Kind: MemberOwner})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	a := NewApp(&Config{DataDir: t.TempDir()}, "http://127.0.0.1:7878", s, &MemoryVault{}, "git")
	req, _ := http.NewRequest(http.MethodGet, "/api/v1/session", nil)
	req.Header.Set("Cookie", "gb_session=fixture")
	// Without a host, only member tokens authenticate.
	if _, err := a.authenticate(req); appError(err).Code != "unauthorized" {
		t.Errorf("a session without a host: %v", err)
	}
	const ownerToken = "bvt_host-owner-token"
	a.SetHost(ownerHost(ownerToken))
	for _, refused := range []string{"other-token", ownerToken, ""} {
		req.Header.Set("Authorization", "Bearer "+refused)
		if _, err := a.authenticate(req); appError(err).Code != "unauthorized" {
			t.Errorf("%q: %v", refused, err)
		}
	}
}

func (ownerHost) MachineAllowed(string, bool) bool  { return false }
func (ownerHost) MachineRunners() map[string]string { return nil }
