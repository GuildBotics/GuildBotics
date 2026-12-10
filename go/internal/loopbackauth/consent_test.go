package loopbackauth

import (
	"crypto/sha256"
	"strings"
	"testing"
)

func TestClientsAreDisplayNames(t *testing.T) {
	t.Parallel()
	for _, ok := range []string{"GuildBotics Desktop", "app_1.2-x", "a"} {
		if !ValidClient(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"", "   ", "a/b", "x:y", "日本", strings.Repeat("a", 65)} {
		if ValidClient(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestRedirectsAreLoopbackHTTPOnly(t *testing.T) {
	t.Parallel()
	for uri, normalized := range map[string]string{
		"http://127.0.0.1:53682/callback": "http://127.0.0.1:53682/callback",
		"http://localhost/cb?x=1":         "http://localhost/cb?x=1",
		"http://[::1]:8080/":              "http://[::1]:8080/",
		"http://LOCALHOST:80/cb":          "http://localhost/cb",
		"http://127.1/cb":                 "http://127.0.0.1/cb",
		"http://[0::1]/cb":                "http://[::1]/cb",
	} {
		u, ok := LoopbackRedirect(uri)
		if !ok {
			t.Errorf("%q refused", uri)
		} else if u.String() != normalized {
			t.Errorf("%q is %q, want %q", uri, u, normalized)
		}
	}
	for _, bad := range []string{
		"https://127.0.0.1/cb",
		"http://example.com/cb",
		"http://localhost.example.com/cb",
		"http://127.0.0.1.example.com/cb",
		"http://user@127.0.0.1/cb",
		"http://127.0.0.1@example.com/cb",
		"http://127.0.0.2/cb",
		"http://127.0.0.1/cb#frag",
		"file:///tmp/x",
		"/relative",
	} {
		if _, ok := LoopbackRedirect(bad); ok {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestVerifiersMatchTheirS256Challenge(t *testing.T) {
	t.Parallel()
	// RFC 7636, appendix B.
	verifier := "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	challenge := "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"
	if !ValidChallenge(challenge) || !VerifierMatches(verifier, challenge) {
		t.Error("the RFC 7636 example does not match")
	}
	if VerifierMatches(verifier+"x", challenge) {
		t.Error("another verifier matches")
	}
	short := sha256.Sum256([]byte("short"))
	if VerifierMatches("short", B64(short[:])) {
		t.Error("a short verifier matches")
	}
	for _, bad := range []string{B64(make([]byte, 31)), "not base64!", challenge[:20] + "\n" + challenge[20:]} {
		if ValidChallenge(bad) {
			t.Errorf("challenge %q accepted", bad)
		}
	}
}
