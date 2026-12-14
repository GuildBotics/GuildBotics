package protocol

import (
	"crypto/sha256"
	"encoding/hex"
)

// ClientTarget is a distributed client build. Its Rust target triple names
// it on the wire and under <data>/clients/<version>/, as the Rust clients
// ask for it; Artifact is the CI artifact it is built as, and Binary its
// executable's name.
type ClientTarget struct{ Triple, Artifact, Binary string }

// ClientTargets are the client builds a Hub publishes together.
var ClientTargets = [...]ClientTarget{
	{"x86_64-pc-windows-gnu", "client-windows", "guildbotics.exe"},
	{"x86_64-unknown-linux-gnu", "client-linux", "guildbotics"},
	{"aarch64-apple-darwin", "client-macos", "guildbotics"},
}

// ClientDigest is the lowercase hex SHA-256 a release names its binary by.
func ClientDigest(binary []byte) string {
	sum := sha256.Sum256(binary)
	return hex.EncodeToString(sum[:])
}
