package client

import "context"

func backupToken(m Machine, port int) (string, bool, error) {
	return m.Keychain(backupService, account(port)).Read()
}

func backupDaemon(ctx context.Context, m Machine, root string, port int, token, lang string) error {
	return launchAgent(ctx, m, root, port, backupService, "backup-serve", token, lang)
}
