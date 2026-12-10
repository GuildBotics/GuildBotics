package basetest

import (
	"fmt"
	"os"
	"os/exec"
	"testing"
)

// roleVariable names the role a re-run test binary plays instead of its tests.
const roleVariable = "GB_TEST_ROLE"

// Main is a package's TestMain: with GB_TEST_ROLE set, the binary plays that
// role -- a server, a hook, an askpass, a contender for a lock -- and exits
// with its code; otherwise it runs the tests.
func Main(m *testing.M, roles map[string]func() int) {
	if name := os.Getenv(roleVariable); name != "" {
		role, ok := roles[name]
		if !ok {
			fmt.Fprintf(os.Stderr, "basetest: no role %q\n", name)
			os.Exit(2)
		}
		os.Exit(role())
	}
	os.Exit(m.Run())
}

// Command runs the test binary in role with env and args. The binary reads
// args after its own flags, from os.Args[1:].
func Command(t *testing.T, role string, env Env, args ...string) *exec.Cmd {
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), binary, args...)
	cmd.Env = env.With(roleVariable, role).List()
	cmd.Dir = env.Home
	return cmd
}
