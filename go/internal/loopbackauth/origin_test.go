package loopbackauth

import (
	"net/http"
	"testing"
)

func TestBaseURLIsSchemeHostPortOnly(t *testing.T) {
	t.Parallel()
	if got, err := NormalizeBaseURL("http://127.0.0.1:7878/"); err != nil || got != "http://127.0.0.1:7878" {
		t.Errorf("got %q, %v", got, err)
	}
	for _, bad := range []string{"http://127.0.0.1:7878/x", "ftp://x", "http://u:p@x:1"} {
		if _, err := NormalizeBaseURL(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestHostsAreTheBaseURLOrLoopbackWithItsPort(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		base, host string
		want       bool
	}{
		{"http://127.0.0.1:7878", "127.0.0.1:7878", true},
		{"http://127.0.0.1:7878", "localhost:7878", true},
		{"http://127.0.0.1:7878", "[::1]:7878", true},
		{"http://127.0.0.1:7878", "127.0.0.1:7879", false},
		{"http://127.0.0.1:7878", "evil.example:7878", false},
		{"http://127.0.0.1:7878", "127.0.0.1", false},
		{"http://127.0.0.1:7878", "", false},
		{"http://branvil.test:80", "branvil.test", true},
		{"http://branvil.test", "branvil.test:80", true},
		{"http://[::1]:7878", "localhost:7878", true},
		{"http://[::1]", "[::1]:7878", false},
	} {
		if got := allowedHost(c.base, c.host); got != c.want {
			t.Errorf("%q, %q: got %v", c.base, c.host, got)
		}
	}
}

func TestRequestsMustNameTheHostAndMayNameOnlyItsOrigin(t *testing.T) {
	t.Parallel()
	check := func(host string, origin ...string) error {
		r := &http.Request{Host: host, Header: http.Header{}}
		for _, o := range origin {
			r.Header.Add("Origin", o)
		}
		return CheckRequest("http://127.0.0.1:7878", r)
	}
	if err := check("LOCALHOST:7878"); err != nil {
		t.Error(err)
	}
	if err := check("localhost:7878", "http://LOCALHOST:7878"); err != nil {
		t.Error(err)
	}
	if err := check(""); err != Misdirected {
		t.Errorf("no host: %v", err)
	}
	if err := check("evil.example:7878"); err != Misdirected {
		t.Errorf("another host: %v", err)
	}
	for _, origin := range []string{"http://127.0.0.1:7878", "https://localhost:7878", "http://evil.example", "null", ""} {
		if err := check("localhost:7878", origin); err != CrossOrigin {
			t.Errorf("%q: %v", origin, err)
		}
	}
	if Misdirected.Status() != http.StatusMisdirectedRequest || CrossOrigin.Status() != http.StatusForbidden {
		t.Error("statuses")
	}
}

func TestResponsesKeepTheirOwnPolicyAndGetTheOthers(t *testing.T) {
	t.Parallel()
	header := http.Header{}
	header.Set("Content-Security-Policy", "default-src 'none'")
	Secure(header, "default-src 'self'")
	for name, want := range map[string]string{
		"Content-Security-Policy": "default-src 'none'",
		"X-Content-Type-Options":  "nosniff",
		"Referrer-Policy":         "no-referrer",
		"X-Frame-Options":         "DENY",
	} {
		if got := header.Values(name); len(got) != 1 || got[0] != want {
			t.Errorf("%s: %q", name, got)
		}
	}
	empty := http.Header{}
	Secure(empty, "default-src 'self'")
	if got := empty.Get("Content-Security-Policy"); got != "default-src 'self'" {
		t.Errorf("CSP: %q", got)
	}
}
