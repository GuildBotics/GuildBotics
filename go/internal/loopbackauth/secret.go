package loopbackauth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"strings"
)

// b64 is base64url without padding; Strict rejects nonzero trailing bits.
var b64 = base64.RawURLEncoding.Strict()

// B64 encodes data as base64url without padding.
func B64(data []byte) string { return b64.EncodeToString(data) }

// DecodeB64 decodes base64url without padding; false when s is not exactly
// that.
func DecodeB64(s string) ([]byte, bool) {
	// Go skips line breaks while decoding, even in strict mode.
	if strings.ContainsAny(s, "\r\n") {
		return nil, false
	}
	data, err := b64.DecodeString(s)
	return data, err == nil
}

// RandomSecret is a random URL-safe secret of n bytes of entropy.
func RandomSecret(n int) string {
	buf := make([]byte, n)
	rand.Read(buf)
	return B64(buf)
}

// HMACSHA256 is the HMAC-SHA256 of message under key (RFC 2104).
func HMACSHA256(key, message []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write(message)
	return mac.Sum(nil)
}

// Digest is what is kept of a token or a session id: the hex of its
// SHA-256.
func Digest(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// DigestMatches reports whether secret has the digest kept, compared in
// constant time.
func DigestMatches(secret, kept string) bool {
	return subtle.ConstantTimeCompare([]byte(Digest(secret)), []byte(kept)) == 1
}
