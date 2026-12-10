package environment

import (
	"testing"

	"guildbotics/go/internal/base/basetest"
)

// testRoles are the roles this package's test binary plays when re-run with
// GB_TEST_ROLE. Test files add theirs from init.
var testRoles = map[string]func() int{}

func TestMain(m *testing.M) {
	basetest.Main(m, testRoles)
}
