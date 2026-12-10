package protocol

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

func TestTokensAreGbtASixteenHexIDAndASecret(t *testing.T) {
	t.Parallel()
	for text, want := range map[string][2]string{
		"gbt_0123456789abcdef_secret":    {"0123456789abcdef", "secret"},
		" gbt_0123456789abcdef_s_e_c \n": {"0123456789abcdef", "s_e_c"},
		"":                               {},
		"gbt_":                           {},
		"gbt_0123456789abcdef_":          {},
		"bvt_0123456789abcdef_x":         {},
		"gbt_0123456789ABCDEF_x":         {},
		"gbt_0123_x":                     {},
	} {
		id, secret, ok := ParseToken(text)
		if ok != (want != [2]string{}) || id != want[0] || secret != want[1] {
			t.Errorf("%q: %q %q %v", text, id, secret, ok)
		}
	}
}

func TestTheProofIsTheHMACOfTheDigest(t *testing.T) {
	t.Parallel()
	mac := hmac.New(sha256.New, []byte("digest"))
	mac.Write([]byte("guildbotics-local-api-proof\nnonce\n0123456789abcdef"))
	if got := Proof("digest", "0123456789abcdef", "nonce"); got != hex.EncodeToString(mac.Sum(nil)) {
		t.Errorf("proof %s", got)
	}
}
