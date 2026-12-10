package loopbackauth

import (
	"errors"
	"net/http"
	"strings"
)

// CSP is the browser policy shared by the host and the embedded code
// service.
const CSP = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; font-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

// Refusal is why a request was refused before anything ran for it.
type Refusal int

const (
	// Misdirected: the `Host` is not the service's (DNS rebinding).
	Misdirected Refusal = iota + 1
	// CrossOrigin: the `Origin` is another site's.
	CrossOrigin
)

func (r Refusal) Error() string {
	if r == Misdirected {
		return "misdirected request"
	}
	return "cross-origin request"
}

// Status is the HTTP status of the refusal: 421 or 403.
func (r Refusal) Status() int {
	if r == Misdirected {
		return http.StatusMisdirectedRequest
	}
	return http.StatusForbidden
}

// NormalizeBaseURL validates a base URL, `http(s)://host:port` with nothing
// after it, and drops its trailing slashes: the form CheckRequest reads.
func NormalizeBaseURL(value string) (string, error) {
	trimmed := strings.TrimRight(value, "/")
	rest, ok := strings.CutPrefix(trimmed, "http://")
	if !ok {
		rest, ok = strings.CutPrefix(trimmed, "https://")
	}
	if !ok {
		return "", errors.New("base_url must start with http:// or https://")
	}
	if rest == "" || strings.ContainsAny(rest, "/?#@") {
		return "", errors.New("base_url must be scheme://host:port with no path, query, or credentials")
	}
	return trimmed, nil
}

// CheckRequest checks that r is for the service at baseURL (as
// NormalizeBaseURL returns it) and, when it names an origin, from the
// service's own. The error is a Refusal.
func CheckRequest(baseURL string, r *http.Request) error {
	host := asciiLower(r.Host)
	if !allowedHost(baseURL, host) {
		return Misdirected
	}
	if origins, ok := r.Header["Origin"]; ok && len(origins) > 0 {
		scheme, _, _ := strings.Cut(baseURL, "://")
		if !VisibleASCII(origins[0]) || asciiLower(origins[0]) != scheme+"://"+host {
			return CrossOrigin
		}
	}
	return nil
}

// allowedHost: the base URL's host and port, or a loopback name with that
// port.
func allowedHost(baseURL, host string) bool {
	scheme, authority, ok := strings.Cut(baseURL, "://")
	if !ok {
		scheme, authority = "http", baseURL
	}
	defaultPort := "80"
	if scheme == "https" {
		defaultPort = "443"
	}
	baseHost, port := splitHostPort(asciiLower(authority), defaultPort)
	reqHost, reqPort := splitHostPort(host, defaultPort)
	return reqPort == port &&
		(reqHost == baseHost || reqHost == "localhost" || reqHost == "127.0.0.1" || reqHost == "[::1]")
}

// splitHostPort splits `host:port`; an IPv6 host keeps its brackets, unlike
// net.SplitHostPort.
func splitHostPort(value, defaultPort string) (string, string) {
	if i := strings.LastIndexByte(value, ':'); i >= 0 {
		h, p := value[:i], value[i+1:]
		if !strings.Contains(p, "]") && (!strings.Contains(h, ":") || strings.HasSuffix(h, "]")) {
			return h, p
		}
	}
	return value, defaultPort
}

// Secure gives a response the security headers it does not set itself, with
// csp as its content security policy: a page may narrow the policy for what
// it does.
func Secure(header http.Header, csp string) {
	for _, h := range [...][2]string{
		{"X-Content-Type-Options", "nosniff"},
		{"Referrer-Policy", "no-referrer"},
		{"X-Frame-Options", "DENY"},
		{"Content-Security-Policy", csp},
	} {
		if _, set := header[h[0]]; !set {
			header[h[0]] = []string{h[1]}
		}
	}
}

func asciiLower(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, s)
}
