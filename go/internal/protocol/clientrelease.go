package protocol

import (
	"crypto/sha256"
	"encoding/hex"
)

// ClientTarget is a distributed client build. Its Rust target triple names
// it on the wire and under <data>/clients/<version>/, as the Rust clients
// ask for it; System is what scripts/build-client.sh and the screens call it,
// and Binary its executable's name.
type ClientTarget struct{ Triple, System, Binary string }

// ClientTargets are the client builds a Hub can publish.
var ClientTargets = [...]ClientTarget{
	{"x86_64-pc-windows-gnu", "windows", "guildbotics.exe"},
	{"x86_64-unknown-linux-gnu", "linux", "guildbotics"},
	{"aarch64-apple-darwin", "macos", "guildbotics"},
}

// ClientDigest is the lowercase hex SHA-256 a release names its binary by.
func ClientDigest(binary []byte) string {
	sum := sha256.Sum256(binary)
	return hex.EncodeToString(sum[:])
}

// ClientProof binds one update request to the Hub's current release.
func ClientProof(nonce, version, target, digest string) []byte {
	return []byte("guildbotics.runner.release.v1\x00" + nonce + "\x00" + version + "\x00" + target + "\x00" + digest)
}
