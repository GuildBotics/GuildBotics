package loopbackauth

import (
	"net/http"
	"testing"
)

func TestCookiesAreFoundByExactNameInAnyHeader(t *testing.T) {
	t.Parallel()
	header := http.Header{}
	header.Add("Cookie", "a_session=1; other=2")
	header.Add("Cookie", "session=3")
	header.Add("Cookie", `quoted="4"; session=5`)
	for name, want := range map[string]string{"session": "3", "other": "2", "quoted": `"4"`} {
		if got, ok := CookieValue(header, name); !ok || got != want {
			t.Errorf("%s: %q, %v", name, got, ok)
		}
	}
	if _, ok := CookieValue(header, "missing"); ok {
		t.Error("missing cookie found")
	}
}

func TestSessionCookiesAreStrictAndHTTPOnly(t *testing.T) {
	t.Parallel()
	if got := SessionSetCookie("s", "v", 60); got != "s=v; Path=/; HttpOnly; SameSite=Strict; Max-Age=60" {
		t.Errorf("Set-Cookie: %q", got)
	}
	if !CSRFMatches("x", "x") || CSRFMatches("x", "y") || CSRFMatches("", "y") {
		t.Error("CSRF secrets match others")
	}
}
