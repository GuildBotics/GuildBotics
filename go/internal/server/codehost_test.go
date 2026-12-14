package server

import (
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/loopbackauth"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/ops/auth"
	"guildbotics/go/internal/server/ops/clientrelease"
)

// A runner's update reads the Hub's client release through Branvil's runner
// API, which asks the Hub as its host.
func TestTheRunnerHostServesTheHubsClientRelease(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	host := branvilOwner{data: data}
	windows := protocol.ClientTargets[0]
	serve := func(binary bool) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/api/v1/runner/clients/"+windows.Triple, nil)
		r.Header.Set("X-Guildbotics-Language", "ja")
		host.RunnerClient(w, r, windows.Triple, binary)
		return w
	}
	var unavailable map[string]string
	if w := serve(false); w.Code != http.StatusServiceUnavailable || json.Unmarshal(w.Body.Bytes(), &unavailable) != nil ||
		unavailable["message"] != base.T("ja", "cli.server.update_unavailable") {
		t.Fatalf("unpublished: %d %s", w.Code, w.Body)
	}
	if err := clientrelease.Publish(data, base.BuildVersion(), [...][]byte{[]byte("windows"), []byte("linux"), []byte("macos")}); err != nil {
		t.Fatal(err)
	}
	// The manifest the Hub's own /clients answers.
	want := map[string]string{"version": base.BuildVersion(), "target": windows.Triple, "sha256": protocol.ClientDigest([]byte("windows"))}
	var manifest map[string]string
	if w := serve(false); w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &manifest) != nil || !maps.Equal(manifest, want) {
		t.Errorf("manifest: %d %s", w.Code, w.Body)
	}
	if w := serve(true); w.Code != http.StatusOK || w.Body.String() != "windows" {
		t.Errorf("binary: %d %s", w.Code, w.Body)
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
	verifier := strings.Repeat("v", 43)
	sum := sha256.Sum256([]byte(verifier))
	const redirect = "http://127.0.0.1:54321/callback"
	to, ok := credentials.Authorize(auth.Authorization{Client: "test-app", RedirectURI: redirect, State: "s",
		CodeChallenge: loopbackauth.B64(sum[:])})
	parsed, err := url.Parse(to)
	if !ok || err != nil {
		t.Fatalf("no consent: %s %v", to, err)
	}
	app, ok, err := credentials.AppToken(auth.Exchange{Code: parsed.Query().Get("code"), RedirectURI: redirect, CodeVerifier: verifier})
	if !ok || err != nil {
		t.Fatalf("no app token: %v", err)
	}
	for _, refused := range []string{app.Token, "", "gbt_unknown_token"} {
		if host.OwnerToken(refused) {
			t.Errorf("Branvil took %q as the owner", refused)
		}
	}
	now = now.Add(auth.SessionLifetime)
	if _, err := host.CheckSession(header, nil); !errors.Is(err, branvil.ErrUnauthorized) {
		t.Errorf("an ended session: %v", err)
	}
}
