package client

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/config/keychain"
)

func TestBackupServiceRetainsGenerations(t *testing.T) {
	for _, leave := range []bool{false, true} {
		env := basetest.NewEnv(t)
		root := filepath.Join(env.Home, ".guildbotics")
		dest := filepath.Join(env.Home, "copies")
		env = env.With("GUILDBOTICS_HOME", root, "GB_BACKUP_DIR", dest, "GB_KEEP_LIGHT", "2", "GB_KEEP_FULL", "3", "GUILDBOTICS_SERVER_PORT", "7878", "XDG_CONFIG_HOME", env.Home)
		tool := filepath.Join(env.Home, "test-tool")
		if err := os.WriteFile(tool, []byte("#!/bin/sh\nprintf sealed"), 0700); err != nil {
			t.Fatal(err)
		}
		var output bytes.Buffer
		m := Machine{Env: Environment{Lookup: func(k string) (string, bool) { v, ok := env.Vars[k]; return v, ok }}, Executable: filepath.Join(root, "bin", "guildbotics"), LookPath: func(string) (string, error) { return tool, nil }, Keychain: func(service, account string) keychain.Item {
			return cleanupKeychainItem{remove: func() error { return nil }}
		}, Stdout: &output, Stderr: &output}
		if err := configureBackup(t.Context(), m, root, 7878, "example"); err != nil {
			t.Fatal(err)
		}
		unit := filepath.Join(env.Home, "systemd", "user", "guildbotics-backup-7878.service")
		if b, err := os.ReadFile(unit); err != nil || !strings.Contains(string(b), " backup-serve\n") {
			t.Fatal("missing service", err)
		}
		generation := filepath.Join(dest, "guildbotics-full", "saved")
		if err := os.MkdirAll(generation, 0700); err != nil {
			t.Fatal(err)
		}
		var err error
		if leave {
			err = Leave(t.Context(), m)
		} else {
			err = configureBackup(t.Context(), m, root, 7878, "")
		}
		if err != nil || !strings.Contains(output.String(), dest) {
			t.Fatal("cleanup", err, output.String())
		}
		if _, err = os.Stat(generation); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{unit, backupConfig(root, 7878), filepath.Join(root, "guildbotics-backup-7878.cred")} {
			if _, err = os.Stat(path); !os.IsNotExist(err) {
				t.Fatal(path)
			}
		}
	}
}
