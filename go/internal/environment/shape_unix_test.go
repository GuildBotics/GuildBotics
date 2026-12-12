//go:build unix

package environment

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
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

// A Windows host path never overlaps what the microVM keeps, so only a POSIX
// host reaches this.
func TestACommandCannotWorkInWhatTheMicroVMKeepsForItself(t *testing.T) {
	t.Parallel()
	m := newShapeMachine(t)
	for _, readOnly := range []bool{true, false} {
		request := m.command(t, m.packaged("x.py"))
		request.Access.ReadOnly = readOnly
		request.Cwd = "/opt/guildbotics/home"
		_, err := shape(m.host, request)
		if failure, ok := errors.AsType[*vm.Failure](err); !ok || failure.Runtime ||
			!strings.Contains(failure.Text("en"), "/opt/guildbotics") {
			t.Errorf("a working directory over the microVM's home: %v", err)
		}
	}
}
