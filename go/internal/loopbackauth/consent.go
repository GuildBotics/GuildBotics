package loopbackauth

import (
	"crypto/sha256"
	"crypto/subtle"
	"strings"

	"guildbotics/go/internal/base"
)

// ValidClient reports whether client is a display name:
// `[A-Za-z0-9 ._-]{1,64}`, not blank.
func ValidClient(client string) bool {
	if len(client) < 1 || len(client) > 64 || strings.Trim(client, " ") == "" {
		return false
	}
	for i := 0; i < len(client); i++ {
		if c := client[i]; !asciiAlphanumeric(c) && !strings.ContainsRune(" ._-", rune(c)) {
			return false
		}
	}
	return true
}

// LoopbackRedirect parses uri if it is an `http` address on this machine's
// loopback without userinfo or fragment, so the code never leaves the
// browser's machine.
func LoopbackRedirect(uri string) (*base.URL, bool) {
	u, err := base.ParseURL(uri)
	if err != nil {
		return nil, false
	}
	_, hasFragment := u.Fragment()
	// The parsed host is normalized (`LOCALHOST`, `127.1`, `[0::1]`).
	host := u.Host()
	loopback := host == "localhost" || host == "127.0.0.1" || host == "[::1]"
	if u.Scheme() != "http" || !loopback || u.Username() != "" || u.Password() != "" || hasFragment {
		return nil, false
	}
	return u, true
}

// ValidChallenge reports whether challenge can be an S256 challenge: a
// base64url (unpadded) SHA-256.
func ValidChallenge(challenge string) bool {
	data, ok := DecodeB64(challenge)
	return ok && len(data) == sha256.Size
}

// VerifierMatches is RFC 7636 S256: challenge is the base64url SHA-256 of a
// 43-128 character verifier.
func VerifierMatches(verifier, challenge string) bool {
	if len(verifier) < 43 || len(verifier) > 128 {
		return false
	}
	sum := sha256.Sum256([]byte(verifier))
	return subtle.ConstantTimeCompare([]byte(B64(sum[:])), []byte(challenge)) == 1
}

func asciiAlphanumeric(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}
