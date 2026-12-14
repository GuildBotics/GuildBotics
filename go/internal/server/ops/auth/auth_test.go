package auth

import (
	"crypto/sha256"
	"encoding/json/v2"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/loopbackauth"
	"guildbotics/go/internal/protocol"
)

// clock is a time the test moves.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func newClock() *clock { return &clock{now: time.Date(2026, 12, 1, 9, 0, 0, 123456789, time.UTC)} }

func open(t *testing.T, data string, now func() time.Time) *Auth {
	t.Helper()
	a, err := Open(data, 8765, now)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func headers(pairs ...string) http.Header {
	h := http.Header{}
	for i := 0; i+1 < len(pairs); i += 2 {
		h.Add(pairs[i], pairs[i+1])
	}
	return h
}

func ownerToken(t *testing.T, a *Auth) string {
	t.Helper()
	text, err := os.ReadFile(a.OwnerTokenPath())
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

// session opens a session through an entry link.
func openSession(t *testing.T, a *Auth) (cookie, csrf string) {
	t.Helper()
	_, code, _ := strings.Cut(a.EntryLink("/").URL, "#")
	cookie, csrf, ok, err := a.StartSession(code)
	if !ok || err != nil {
		t.Fatalf("the entry code opened no session: %v", err)
	}
	return cookie, csrf
}

func challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return loopbackauth.B64(sum[:])
}

func queryValue(t *testing.T, raw, key string) string {
	t.Helper()
	u, err := base.ParseURL(raw)
	if err != nil {
		t.Fatal(err)
	}
	for _, pair := range u.QueryPairs() {
		if pair[0] == key {
			return pair[1]
		}
	}
	t.Fatalf("%s has no %s", raw, key)
	return ""
}

func TestRunnerConsentRejectsInvalidDeviceIdentifiers(t *testing.T) {
	t.Parallel()
	a := open(t, t.TempDir(), time.Now)
	for _, id := range []string{"", "not-a-device", "0123456789abcdef0123456789abcdef00", "../other-runner"} {
		request := Authorization{Runner: &id, Client: "runner", RedirectURI: "http://127.0.0.1:54321/callback",
			State: "fixture", CodeChallenge: strings.Repeat("a", 43)}
		if _, ok := a.Authorize(request); ok {
			t.Errorf("%q was consented to", id)
		}
	}
}

func TestSessionUseNeverRenewsItsThirtyDayExpiryAndExpiredCookiesAreRefused(t *testing.T) {
	t.Parallel()
	c := newClock()
	a := open(t, t.TempDir(), c.Now)
	cookie, csrf := openSession(t, a)
	if SessionLifetime != 30*24*time.Hour {
		t.Errorf("lifetime %v", SessionLifetime)
	}
	expires := a.records.Sessions[loopbackauth.Digest(cookie)].ExpiresAt
	if want := seconds(c.Now().Add(SessionLifetime)); expires != want {
		t.Errorf("expires at %v, not %v", expires, want)
	}
	h := headers("Cookie", a.CookieName()+"="+cookie, loopbackauth.CSRFHeader, csrf)
	for range 3 {
		c.Advance(24 * time.Hour)
		if denied := a.Authenticate("POST", h, false); denied != 0 {
			t.Errorf("denied %v", denied)
		}
		if got, ok := a.SessionCSRF(h); !ok || got != csrf {
			t.Errorf("csrf %q", got)
		}
	}
	if a.records.Sessions[loopbackauth.Digest(cookie)].ExpiresAt != expires {
		t.Error("using the session renewed it")
	}
	c.Advance(27 * 24 * time.Hour)
	if _, ok := a.SessionCSRF(h); ok {
		t.Error("an expired session was read")
	}
	for _, method := range []string{"GET", "POST"} {
		if denied := a.Authenticate(method, h, false); denied != Unauthorized {
			t.Errorf("%s: %v", method, denied)
		}
	}
}

func TestAppConsentPKCEIsSingleUseBoundToRedirectAndRevokesThePreviousAppToken(t *testing.T) {
	t.Parallel()
	c := newClock()
	data := t.TempDir()
	a := open(t, data, c.Now)
	verifier := strings.Repeat("a", 43)
	const redirect = "http://127.0.0.1:54321/callback?own=value"
	consentCode := func() string {
		to, ok := a.Authorize(Authorization{Client: "test-app", RedirectURI: redirect, State: "state-1", CodeChallenge: challenge(verifier)})
		if !ok {
			t.Fatal("no consent")
		}
		if queryValue(t, to, "own") != "value" || queryValue(t, to, "state") != "state-1" {
			t.Errorf("redirect %s", to)
		}
		return queryValue(t, to, "code")
	}
	exchange := func(code, uri, verifier string) (Issued, bool) {
		issued, ok, err := a.AppToken(Exchange{code, uri, verifier})
		if err != nil {
			t.Fatal(err)
		}
		return issued, ok
	}
	code := consentCode()
	issued, ok := exchange(code, redirect, verifier)
	if !ok || issued.Label != "app:test-app" {
		t.Fatalf("issued %+v", issued)
	}
	if _, ok := exchange(code, redirect, verifier); ok {
		t.Error("a code was spent twice")
	}
	if !a.knownToken(issued.Token, true) || a.knownToken(issued.Token, false) {
		t.Error("an app token is known only where apps are allowed")
	}
	records, _ := os.ReadFile(filepath.Join(protocol.CredentialsDir(data, 8765), "auth.json"))
	if strings.Contains(string(records), issued.Token) {
		t.Error("the records hold a token")
	}
	moved := t.TempDir()
	if err := CopyRegistrations(data, moved, 8765); err != nil {
		t.Fatal(err)
	}
	restored := open(t, moved, c.Now)
	if !restored.knownToken(issued.Token, true) || restored.knownToken(ownerToken(t, a), false) {
		t.Fatal("expected only app access to survive transfer")
	}
	next, _ := exchange(consentCode(), redirect, verifier)
	if !a.knownToken(next.Token, true) || a.knownToken(issued.Token, true) {
		t.Error("a new app token did not replace the previous one")
	}
	for _, c := range [][2]string{{"http://127.0.0.1:54321/other", verifier}, {redirect, "wrong"}} {
		code := consentCode()
		if _, ok := exchange(code, c[0], c[1]); ok {
			t.Errorf("exchanged with %v", c)
		}
		if _, ok := exchange(code, redirect, verifier); ok {
			t.Error("a refused exchange left its code")
		}
	}
	code = consentCode()
	c.Advance(loopbackauth.CodeLifetime + time.Second)
	if _, ok := exchange(code, redirect, verifier); ok {
		t.Error("an expired code was exchanged")
	}
	for _, uri := range []string{
		"https://example.com/callback",
		"http://0.0.0.0:123/callback",
		"http://127.0.0.1:123/callback?code=owned",
		"http://127.0.0.1:123/callback?state=owned",
	} {
		if _, ok := a.Authorize(Authorization{Client: "test-app", RedirectURI: uri, State: "state", CodeChallenge: strings.Repeat("a", 43)}); ok {
			t.Errorf("%s was consented to", uri)
		}
	}
}

func TestTokensAreGbtASixteenHexIDAndASecret(t *testing.T) {
	t.Parallel()
	id, digest, text := newToken()
	gotID, secret, ok := protocol.ParseToken(text)
	if !ok || gotID != id || secret != text[21:] || !loopbackauth.DigestMatches(secret, digest) {
		t.Errorf("%s: %s %s %v", text, gotID, secret, ok)
	}
}

func TestTheOwnerFileAuthenticatesAndSurvivesARestart(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	a := open(t, data, time.Now)
	token := ownerToken(t, a)
	bearer := headers("Authorization", "Bearer "+strings.TrimSpace(token))
	if denied := a.Authenticate("POST", bearer, false); denied != 0 {
		t.Errorf("denied %v", denied)
	}
	if denied := a.Authenticate("GET", headers("Authorization", "bearer "+strings.TrimSpace(token)), false); denied != 0 {
		t.Errorf("lowercase scheme: %v", denied)
	}
	for _, h := range []http.Header{headers("Authorization", "Bearer gbt_0123456789abcdef_nope"), {}} {
		if denied := a.Authenticate("GET", h, false); denied != Unauthorized {
			t.Errorf("%v: %v", h, denied)
		}
	}
	again := open(t, data, time.Now)
	if ownerToken(t, again) != token {
		t.Error("a restart replaced the owner token")
	}
	if denied := again.Authenticate("GET", bearer, false); denied != 0 {
		t.Errorf("after a restart: %v", denied)
	}
}

func TestAReplacedOwnerFileRevokesItsTokenAndEndsEverySession(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	a := open(t, data, time.Now)
	old := ownerToken(t, a)
	cookie, _ := openSession(t, a)
	if err := os.WriteFile(a.OwnerTokenPath(), []byte("something else"), 0o600); err != nil {
		t.Fatal(err)
	}
	again := open(t, data, time.Now)
	if ownerToken(t, again) == old {
		t.Error("the owner token was kept")
	}
	if denied := again.Authenticate("GET", headers("Authorization", "Bearer "+strings.TrimSpace(old)), false); denied != Unauthorized {
		t.Errorf("the old token: %v", denied)
	}
	if _, ok := again.SessionCSRF(headers("Cookie", again.CookieName()+"="+cookie)); ok {
		t.Error("a session survived")
	}
}

func TestAnEntryCodeOpensOneSessionWhoseWritesCarryItsCSRF(t *testing.T) {
	t.Parallel()
	a := open(t, t.TempDir(), time.Now)
	link := a.EntryLink("/commands?x=1")
	if !strings.HasPrefix(link.URL, "http://127.0.0.1:8765/enter?next=%2Fcommands%3Fx%3D1#") {
		t.Errorf("link %s", link.URL)
	}
	_, code, _ := strings.Cut(link.URL, "#")
	if _, _, ok, _ := a.StartSession("other"); ok {
		t.Error("an unknown code opened a session")
	}
	cookie, csrf, ok, err := a.StartSession(code)
	if !ok || err != nil {
		t.Fatal(err)
	}
	if _, _, ok, _ := a.StartSession(code); ok {
		t.Error("a code opened two sessions")
	}
	h := headers("Cookie", a.CookieName()+"="+cookie)
	if got, ok := a.SessionCSRF(h); !ok || got != csrf {
		t.Errorf("csrf %q", got)
	}
	if denied := a.Authenticate("GET", h, false); denied != 0 {
		t.Errorf("GET: %v", denied)
	}
	if denied := a.Authenticate("POST", h, false); denied != CSRFMismatch {
		t.Errorf("POST without CSRF: %v", denied)
	}
	h.Set(loopbackauth.CSRFHeader, csrf)
	if denied := a.Authenticate("POST", h, false); denied != 0 {
		t.Errorf("POST: %v", denied)
	}
	// Another port's cookie is not this server's.
	if denied := a.Authenticate("GET", headers("Cookie", "guildbotics_session_8766="+cookie), false); denied != Unauthorized {
		t.Errorf("another port's cookie: %v", denied)
	}
	if url, _, _ := strings.Cut(a.EntryLink("/").URL, "#"); url != "http://127.0.0.1:8765/enter" {
		t.Errorf("link %s", url)
	}
}

// carriers are the spellings of where a credential travels, which only
// authentication and the protocol write.
var carriers = []string{protocol.OwnerTokenFile, cookiePrefix, loopbackauth.CSRFHeader}

func offenders(t *testing.T, dir string, skip func(string) bool) []string {
	t.Helper()
	var found []string
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || skip(path) {
			return err
		}
		source, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		lower := strings.ToLower(string(source))
		for _, carrier := range carriers {
			if strings.Contains(lower, carrier) {
				found = append(found, path)
				break
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func TestCredentialCarrierSpellingsAreOwnedByAuthentication(t *testing.T) {
	t.Parallel()
	here, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(here, "..", "..", "..", "..", "..")
	owned := func(path string) bool { return filepath.Dir(path) == here }
	var found []string
	for _, dir := range []string{"go/internal/server", "go/internal/hubcli", "go/internal/cli", "go/internal/client", "go/cmd"} {
		if _, err := os.Stat(filepath.Join(root, dir)); err == nil {
			found = append(found, offenders(t, filepath.Join(root, dir), owned)...)
		}
	}
	if len(found) > 0 {
		t.Errorf("unexpected credential carrier spellings in %v", found)
	}
	canary := t.TempDir()
	misplaced := filepath.Join(canary, "transport.go")
	if err := os.WriteFile(misplaced, []byte(`const cookie = "`+cookiePrefix+`"`), 0o600); err != nil {
		t.Fatal(err)
	}
	if found := offenders(t, canary, owned); len(found) != 1 || found[0] != misplaced {
		t.Errorf("the canary: %v", found)
	}
}

func TestTheProofIsTheHMACOfTheTokensDigest(t *testing.T) {
	t.Parallel()
	a := open(t, t.TempDir(), time.Now)
	id, secret, _ := protocol.ParseToken(ownerToken(t, a))
	nonce := strings.Repeat("0", 64)
	want := protocol.Proof(loopbackauth.Digest(secret), id, nonce)
	if got, ok := a.Proof(id, nonce); !ok || got != want {
		t.Errorf("proof %s", got)
	}
	if _, ok := a.Proof("0123456789abcdef", nonce); ok {
		t.Error("a proof for an unknown token")
	}
}

func TestRecordsThePythonVersionWroteAreReadAndKept(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	dir := protocol.CredentialsDir(data, 8765)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// As pydantic's model_dump_json writes them.
	const secret = "s3cr3t-of-the-app"
	written := `{"tokens":{"00112233445566ff":{"label":"app:Laptop","digest":"` + loopbackauth.Digest(secret) +
		`","created_at":"2026-11-01T00:00:00.123456Z"}},"sessions":{"` + loopbackauth.Digest("cookie") +
		`":{"csrf":"c","expires_at":4102444800.5}}}`
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(written), 0o600); err != nil {
		t.Fatal(err)
	}
	a := open(t, data, time.Now)
	app := headers("Authorization", "Bearer gbt_00112233445566ff_"+secret)
	if denied := a.Authenticate("GET", app, false); denied != Unauthorized {
		t.Errorf("an app token on an owner route: %v", denied)
	}
	if denied := a.Authenticate("POST", app, true); denied != 0 {
		t.Errorf("an app token where apps are allowed: %v", denied)
	}
	// A new owner token ends the sessions, and keeps the app's token.
	if _, ok := a.SessionCSRF(headers("Cookie", a.CookieName()+"=cookie")); ok {
		t.Error("a session survived the new owner token")
	}
	text, err := os.ReadFile(filepath.Join(dir, "auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	var kept struct {
		Tokens map[string]struct {
			Label string `json:"label"`
		} `json:"tokens"`
	}
	if err := json.Unmarshal(text, &kept); err != nil {
		t.Fatal(err)
	}
	if kept.Tokens["00112233445566ff"].Label != "app:Laptop" || len(kept.Tokens) != 2 {
		t.Errorf("kept %s", text)
	}
}

func TestAnUnreadableRecordFileIsAnErrorNamingIt(t *testing.T) {
	t.Parallel()
	for _, written := range []string{"{", `{"tokens":{},"extra":1}`, `{"tokens":{"x":{"label":"l"}}}`} {
		data := t.TempDir()
		path := filepath.Join(protocol.CredentialsDir(data, 8765), "auth.json")
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(written), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := Open(data, 8765, time.Now)
		unreadable, ok := err.(*UnreadableRecordsError)
		if !ok || unreadable.Path != path || !strings.Contains(unreadable.Sentence("en"), path) {
			t.Errorf("%s: %v", written, err)
		}
		if text, _ := os.ReadFile(path); string(text) != written {
			t.Errorf("%s was rewritten", written)
		}
		if _, err := os.Stat(filepath.Join(filepath.Dir(path), protocol.OwnerTokenFile)); err == nil {
			t.Errorf("%s: an owner token was written", written)
		}
	}
}

func TestCredentialsAreReadableByTheirOwnerOnly(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no permission bits")
	}
	data := t.TempDir()
	a := open(t, data, time.Now)
	dir := protocol.CredentialsDir(data, 8765)
	for path, want := range map[string]fs.FileMode{
		dir: 0o700, a.OwnerTokenPath(): 0o600, filepath.Join(dir, "auth.json"): 0o600,
	} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != want {
			t.Errorf("%s: %v", path, info.Mode().Perm())
		}
	}
}
