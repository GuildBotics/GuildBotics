package loopbackauth

import (
	"encoding/hex"
	"testing"
)

func TestDigestsMatchOnlyTheirSecret(t *testing.T) {
	t.Parallel()
	kept := Digest("secret")
	if kept != "2bb80d537b1da3e38bd30361aa855686bde0eacd7162fef6a25fe97bf527a25b" {
		t.Errorf("digest %q", kept)
	}
	if !DigestMatches("secret", kept) || DigestMatches("secret!", kept) || DigestMatches("secret", "") {
		t.Error("digests match other secrets")
	}
}

func TestHMACMatchesRFC4231Case2(t *testing.T) {
	t.Parallel()
	mac := hex.EncodeToString(HMACSHA256([]byte("Jefe"), []byte("what do ya want for nothing?")))
	if mac != "5bdcc146bf60754e6a042426089575c75a003f089d2739839dec58b964ec3843" {
		t.Errorf("mac %q", mac)
	}
}

func TestSecretsAreURLSafeAndUnpadded(t *testing.T) {
	t.Parallel()
	secret := RandomSecret(32)
	if len(secret) != 43 {
		t.Errorf("length %d", len(secret))
	}
	if data, ok := DecodeB64(secret); !ok || len(data) != 32 {
		t.Errorf("decoded %d bytes, %v", len(data), ok)
	}
	if secret == RandomSecret(32) {
		t.Error("two secrets are equal")
	}
	if got := B64([]byte{0xfb, 0xff}); got != "-_8" {
		t.Errorf("B64: %q", got)
	}
	for _, bad := range []string{"-_8=", "-_9", "-_\n8", "-_\r8", "+/8"} {
		if _, ok := DecodeB64(bad); ok {
			t.Errorf("%q decoded", bad)
		}
	}
}
