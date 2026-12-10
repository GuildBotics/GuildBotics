package loopbackauth

import (
	"crypto/subtle"
	"net/http"
	"strconv"
	"strings"
)

// CSRFHeader is the header every browser write sends its session's CSRF
// secret in.
const CSRFHeader = "x-guildbotics-csrf"

// SessionSetCookie is the `Set-Cookie` value of a session: never read by
// scripts, and never sent by a request another site starts.
func SessionSetCookie(name, value string, maxAgeSeconds int64) string {
	return name + "=" + value + "; Path=/; HttpOnly; SameSite=Strict; Max-Age=" +
		strconv.FormatInt(maxAgeSeconds, 10)
}

// CookieValue is the raw value of the first cookie name in any `Cookie`
// header. http.Request.Cookie would also unquote and validate it.
func CookieValue(header http.Header, name string) (string, bool) {
	for _, text := range header.Values("Cookie") {
		if !VisibleASCII(text) {
			continue
		}
		for part := range strings.SplitSeq(text, ";") {
			if k, v, ok := strings.Cut(strings.Trim(part, " \t"), "="); ok && k == name {
				return v, true
			}
		}
	}
	return "", false
}

// CSRFMatches reports whether the CSRF secret a request sent is its
// session's, compared in constant time.
func CSRFMatches(sent, session string) bool {
	return subtle.ConstantTimeCompare([]byte(sent), []byte(session)) == 1
}

// VisibleASCII is what a header value must be to be read as text: visible
// ASCII, space and tab.
func VisibleASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; (c < ' ' && c != '\t') || c > '~' {
			return false
		}
	}
	return true
}
