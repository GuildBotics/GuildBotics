//go:build unix

package environment

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"guildbotics/go/internal/vm"
)

func TestRemoteCopyKeepsTheClientNameEvenWhenTheHubHasASymlinkThere(t *testing.T) {
	t.Parallel()
	m := newShapeMachine(t)
	alias := filepath.Join(hostNamed(t, m.host.Home), "client-name")
	if err := os.Symlink(m.workspace, alias); err != nil {
		t.Fatal(err)
	}
	run := m.command(t, m.packaged("probe.py"))
	run.ClientCopy, run.RemoteCopy, run.Cwd = true, true, alias
	made := mustShape(t, m.host, run)
	if made.Cwd != alias || !slices.ContainsFunc(made.Mounts, func(mount vm.Mount) bool { return mount.Guest == alias && mount.Host == "" }) {
		t.Errorf("%s: %+v", made.Cwd, made.Mounts)
	}
}
