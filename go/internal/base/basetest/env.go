package basetest

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

// Env is a process environment given as a value, as the entry points pass
// theirs down: a fresh HOME and the variables a test sets, built from empty.
type Env struct {
	Home string
	Vars map[string]string
}

// windowsSystem are the variables Windows resolves its system folders from,
// which every process there inherits: without ProgramData the microVM
// runtime cannot find where it keeps its configuration.
var windowsSystem = []string{"SystemRoot", "SystemDrive", "windir", "ProgramData", "ALLUSERSPROFILE"}

// NewEnv is an environment with a temporary HOME and the PATH of the test
// process, so tests reach git and the other tools they run, and on Windows
// the system's own variables. HOME is spelled as the product resolves it:
// macOS reaches the temporary directory through /var, a link to /private/var.
func NewEnv(t *testing.T) Env {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	vars := map[string]string{"HOME": home, "PATH": os.Getenv("PATH")}
	if runtime.GOOS == "windows" {
		vars["USERPROFILE"] = home
		for _, key := range windowsSystem {
			vars[key] = os.Getenv(key)
		}
	}
	return Env{Home: home, Vars: vars}
}

// With is a copy of e with the variables set.
func (e Env) With(pairs ...string) Env {
	vars := make(map[string]string, len(e.Vars)+len(pairs)/2)
	for key, value := range e.Vars {
		vars[key] = value
	}
	for i := 0; i+1 < len(pairs); i += 2 {
		vars[pairs[i]] = pairs[i+1]
	}
	return Env{Home: e.Home, Vars: vars}
}

// List is the environment as exec.Cmd.Env takes it, in a stable order.
func (e Env) List() []string {
	list := make([]string, 0, len(e.Vars))
	for key, value := range e.Vars {
		list = append(list, key+"="+value)
	}
	slices.Sort(list)
	return list
}
