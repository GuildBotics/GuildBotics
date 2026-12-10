package base

import (
	"os"
	"slices"
	"strings"
	"testing"
)

func TestACommandRunsWithOnlyItsOwnEnvironmentAndDirectory(t *testing.T) {
	t.Parallel()
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	env := []string{"GB_EXAMPLE=1"}
	cmd := Command(t.Context(), program, []string{"-test.run=^$"}, env, dir)
	// Windows adds this process's SYSTEMROOT, and nothing else.
	inherited := slices.DeleteFunc(cmd.Environ(), func(v string) bool {
		return slices.Contains(env, v) || strings.HasPrefix(v, "SYSTEMROOT=")
	})
	if cmd.Dir != dir || !slices.Equal(cmd.Env, env) || len(inherited) > 0 {
		t.Errorf("the child gets Dir %q and environment %q", cmd.Dir, cmd.Environ())
	}
	for _, c := range []struct {
		name, program, dir string
		env                []string
	}{
		{"a program looked up in PATH", "git", dir, env},
		{"a relative directory", program, ".", env},
		{"this process's environment", program, dir, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Error("Command started it")
				}
			}()
			Command(t.Context(), c.program, nil, c.env, c.dir)
		})
	}
}
