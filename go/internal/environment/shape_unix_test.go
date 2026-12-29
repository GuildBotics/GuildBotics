//go:build unix

package environment

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"guildbotics/go/internal/vm"
)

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

func TestAWorkspacePathCannotSplitWhereGoKeepsModules(t *testing.T) {
	t.Parallel()
	m := newShapeMachine(t)
	parent := filepath.Join(filepath.Dir(m.workspace), "team:blue")
	if err := os.Mkdir(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(parent, "workspace")
	if err := os.Rename(m.workspace, moved); err != nil {
		t.Fatal(err)
	}
	m.workspace = moved
	request := m.command(t, m.packaged("x.py"))
	request.Access.ReadOnly = false
	made := mustShape(t, m.host, request)
	list := filepath.SplitList(made.Env["GOPATH"])
	if len(list) != 1 || !strings.HasPrefix(list[0], made.Env["GOCACHE"]+"/") {
		t.Errorf("GOPATH %q is not one directory of the cache %q", list, made.Env["GOCACHE"])
	}
}
