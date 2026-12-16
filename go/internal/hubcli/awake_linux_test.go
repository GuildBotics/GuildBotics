package hubcli

import (
	"os"
	"path/filepath"
	"testing"

	"guildbotics/go/internal/base"
)

func TestHubLinuxWorkDoesNotInhibitSleep(t *testing.T) {
	home := t.TempDir()
	t.Setenv(base.UserHomeEnv(), home)
	t.Setenv(base.HomeEnv, filepath.Join(home, "machine"))
	t.Setenv("PATH", home+":"+os.Getenv("PATH"))
	writeFixture(t, filepath.Join(home, "systemd-inhibit"), "#!/bin/sh\n: >called\n", 0700)
	opts, err := ServerOptions("en")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(opts.Data, 0700); err != nil {
		t.Fatal(err)
	}
	release := opts.Commands.KeepAwake()
	release()
	if _, err := os.Stat(filepath.Join(opts.Data, "called")); !os.IsNotExist(err) {
		t.Fatal("started systemd-inhibit")
	}
}
