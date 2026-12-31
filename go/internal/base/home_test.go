package base

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"guildbotics/go/internal/base/basetest"
)

// envOf is a LookupEnv of the given variables only.
func envOf(vars map[string]string) LookupEnv {
	return func(name string) (string, bool) {
		value, ok := vars[name]
		return value, ok
	}
}

func TestTheRootIsTheConfiguredOneOrUnderHome(t *testing.T) {
	t.Parallel()
	home := filepath.Join(t.TempDir(), "o")
	explicit, err := rootFrom("/x", true, home, func() string { panic("the explicit root wins") })
	if err != nil || explicit != "/x" {
		t.Errorf("the explicit root is %q, %v", explicit, err)
	}
	if root, err := rootFrom("", false, home, func() string { return "/installed" }); err != nil || root != "/installed" {
		t.Errorf("the installed root is %q, %v", root, err)
	}
	if root, err := MachineRoot(envOf(map[string]string{UserHomeEnv(): home})); err != nil ||
		root != filepath.Join(home, ".guildbotics") {
		t.Errorf("the root under home is %q, %v", root, err)
	}
	for _, vars := range []map[string]string{
		{HomeEnv: "", UserHomeEnv(): home},
		{UserHomeEnv(): ""},
		{},
	} {
		if root, err := MachineRoot(envOf(vars)); err == nil {
			t.Errorf("%v gives the root %q", vars, root)
		}
	}
	identity, err := IdentityRoot(envOf(map[string]string{HomeEnv: home, IdentityRootEnv: "  /ids  "}))
	if err != nil || identity != "/ids" {
		t.Errorf("the configured identity root is %q, %v", identity, err)
	}
	if identity, err := IdentityRoot(envOf(map[string]string{HomeEnv: home, IdentityRootEnv: " "})); err != nil ||
		identity != filepath.Join(home, "identity") {
		t.Errorf("the identity root is %q, %v", identity, err)
	}
}

func init() {
	testRoles["hold-source"] = func() int {
		sourceRoot = os.Args[1]
		HoldSourceTree()
		_, _ = os.Stdout.Write([]byte{1})
		_, _ = io.Copy(io.Discard, os.Stdin)
		return 0
	}
}

func TestASourceTreeIsRemovedOnlyOnceNoProcessHoldsIt(t *testing.T) {
	t.Parallel()
	tree := filepath.Join(t.TempDir(), "build")
	writeTestFile(t, filepath.Join(tree, "guildbotics", "x"), "")
	writeTestFile(t, filepath.Join(tree, "go.mod"), "")
	if runtime.GOOS == "windows" {
		writeTestFile(t, filepath.Join(tree, ".hub-source.lock"), "")
	}
	holder := basetest.Command(t, "hold-source", basetest.NewEnv(t), tree)
	stop, err := holder.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	ready, err := holder.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = stop.Close()
		if holder.ProcessState == nil {
			_ = holder.Wait()
		}
	}()
	if _, err := io.ReadFull(ready, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(tree, "go.mod"), "module updated")
	if removed, err := RemoveUnusedTree(tree); removed || err != nil {
		t.Fatalf("a held tree was removed: %v, %v", removed, err)
	}
	if _, err := os.Stat(filepath.Join(tree, "guildbotics")); err != nil {
		t.Fatal(err)
	}
	_ = stop.Close()
	if err := holder.Wait(); err != nil {
		t.Fatal(err)
	}
	if removed, err := RemoveUnusedTree(tree); !removed || err != nil {
		t.Fatalf("an unused tree was kept: %v, %v", removed, err)
	}
	if _, err := os.Lstat(tree); !os.IsNotExist(err) {
		t.Errorf("the tree is still there: %v", err)
	}
	interrupted := filepath.Join(t.TempDir(), "interrupted")
	writeTestFile(t, filepath.Join(interrupted, "node_modules", "x"), "")
	if removed, err := RemoveUnusedTree(interrupted); !removed || err != nil {
		t.Fatalf("an interrupted build was kept: %v, %v", removed, err)
	}
}

// writeTestFile writes text to path, making its directories.
func writeTestFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}
