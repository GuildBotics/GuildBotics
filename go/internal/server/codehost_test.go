package server

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/ops/auth"
	"guildbotics/go/internal/server/ops/clientrelease"
)

// A runner's update reads the Hub's client release through Branvil's runner
// API, which asks the Hub as its host.
func TestAuthenticatedWindowsRelease(t *testing.T) {
	data := t.TempDir()
	target := protocol.ClientTargets[0]
	host := branvilOwner{data: data, vault: &branvil.MemoryVault{}}
	if err := clientrelease.Publish(data, base.BuildVersion(), target, []byte("windows")); err != nil {
		t.Fatal(err)
	}
	nonce := strings.Repeat("ab", 32)
	request := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/api/v1/runner/clients/"+target.Triple+"?nonce="+nonce, nil)
		host.RunnerClient(w, r, target.Triple, false)
		return w
	}
	if request().Code == 200 {
		t.Fatal("missing key")
	}
	key, err := clientrelease.PublicKey(host.vault)
	if err != nil {
		t.Fatal(err)
	}
	w := request()
	var manifest map[string]string
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &manifest) != nil {
		t.Fatal(w.Code)
	}
	sig, err := hex.DecodeString(manifest["signature"])
	if err != nil || !ed25519.Verify(key, protocol.ClientProof(nonce, base.BuildVersion(), target.Triple, protocol.ClientDigest([]byte("windows"))), sig) {
		t.Fatal("invalid proof")
	}
	binary := httptest.NewRecorder()
	host.RunnerClient(binary, httptest.NewRequest("GET", "/api/v1/runner/clients/"+target.Triple+"/binary", nil), target.Triple, true)
	if binary.Code != 200 || binary.Body.String() != "windows" {
		t.Fatalf("binary: %d %s", binary.Code, binary.Body)
	}
}

// Branvil, embedded, takes the Hub owner by the live session cookie of this
// port with its CSRF value on writes, or by the owner file's token, never
// by an app's token.
func TestBranvilUsesOnlyTheLiveOwnerCookieItsCSRFAndTheOwnerFileToken(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	credentials, err := auth.Open(t.TempDir(), 8765, clock)
	if err != nil {
		t.Fatal(err)
	}
	otherPort, err := auth.Open(t.TempDir(), 8766, clock)
	if err != nil {
		t.Fatal(err)
	}
	host := branvilOwner{auth: credentials}
	_, code, _ := strings.Cut(credentials.EntryLink("/").URL, "#")
	cookie, csrf, ok, err := credentials.StartSession(code)
	if !ok || err != nil {
		t.Fatalf("no session: %v", err)
	}
	header := credentials.CookieName() + "=" + cookie
	for _, sent := range []*string{nil, &csrf} {
		if got, err := host.CheckSession(header, sent); err != nil || got != csrf {
			t.Errorf("the session with CSRF %v: %q %v", sent, got, err)
		}
	}
	for _, bad := range []string{"", "wrong"} {
		if _, err := host.CheckSession(header, &bad); !errors.Is(err, branvil.ErrCSRFMismatch) {
			t.Errorf("CSRF %q: %v", bad, err)
		}
	}
	for _, bad := range []string{"", otherPort.CookieName() + "=" + cookie, "branvil_session_8765=" + cookie} {
		if _, err := host.CheckSession(bad, nil); !errors.Is(err, branvil.ErrUnauthorized) {
			t.Errorf("cookie %q: %v", bad, err)
		}
	}
	owner, err := os.ReadFile(credentials.OwnerTokenPath())
	if err != nil {
		t.Fatal(err)
	}
	if !host.OwnerToken(strings.TrimSpace(string(owner))) {
		t.Error("the owner file's token was refused")
	}
	key := base64.StdEncoding.EncodeToString([]byte("\x00\x00\x00\x0bssh-ed25519\x00\x00\x00\x20" + strings.Repeat("x", 32)))
	code, r, err := credentials.Apply(key, "test-app")
	if err != nil {
		t.Fatal(err)
	}
	if err := credentials.Decide(code, []auth.Role{auth.Member}); err != nil {
		t.Fatal(err)
	}
	_, app, err := credentials.Redeem(<-r)
	if err != nil {
		t.Fatal(err)
	}
	for _, refused := range []string{app, "", "gbt_unknown_token"} {
		if host.OwnerToken(refused) {
			t.Errorf("Branvil took %q as the owner", refused)
		}
	}
	now = now.Add(auth.SessionLifetime)
	if _, err := host.CheckSession(header, nil); !errors.Is(err, branvil.ErrUnauthorized) {
		t.Errorf("an ended session: %v", err)
	}
}
