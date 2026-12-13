//go:build unix

package environment

import (
	"errors"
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
