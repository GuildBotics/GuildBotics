package hubcli

import "guildbotics/go/internal/branvil"

// Append in release order, one entry per destination version. Each converter
// skips records outside its input version and edits only files returned by
// stagedFile. The baseline (Branvil 60, shared 6, local 6) needs no entries.
var upgradePath = []upgradeStep{
	{"shared", 7, upgradeMemberSettings},
	{"branvil", 61, upgradeCodeScanning},
	{"branvil", 62, upgradeNotices},
}

func upgradeNotices(_ dataRoots, host string, stage func(string) (string, error)) error {
	return branvil.UpgradeNotices(host, stage)
}

func upgradeCodeScanning(_ dataRoots, host string, stage func(string) (string, error)) error {
	return branvil.UpgradeCodeScanning(host, stage)
}
