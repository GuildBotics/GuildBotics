package protocol

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"strconv"
	"strings"
)

// The framing of the server's tokens, which its clients share.

const (
	// OwnerTokenFile holds the owner's token, beside the server's records.
	OwnerTokenFile = "owner.token"
	// TokenPrefix starts every token: gbt_<16 lowercase hex id>_<secret>.
	TokenPrefix = "gbt"
)

// Proof is what the holder of a token's digest answers to nonce, so that a
// client can tell the port's holder is its server before sending the token.
func Proof(digest, tokenID, nonce string) string {
	mac := hmac.New(sha256.New, []byte(digest))
	mac.Write([]byte("guildbotics-local-api-proof\n" + nonce + "\n" + tokenID))
	return hex.EncodeToString(mac.Sum(nil))
}

// ParseToken is the id and the secret of a token's text, surrounding white
// space aside.
func ParseToken(text string) (id, secret string, ok bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(text), TokenPrefix+"_")
	if !ok {
		return "", "", false
	}
	id, secret, ok = strings.Cut(rest, "_")
	if !ok || len(id) != 16 || secret == "" ||
		strings.ContainsFunc(id, func(r rune) bool { return (r < '0' || r > '9') && (r < 'a' || r > 'f') }) {
		return "", "", false
	}
	return id, secret, true
}

// CredentialsDir is where the credentials of the server on port are kept,
// under data.
func CredentialsDir(data string, port int) string {
	return filepath.Join(data, "server", strconv.Itoa(port))
}
