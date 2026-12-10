//go:build unix

package workspace

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"guildbotics/go/internal/base"
)

func link(t *testing.T, target, name string) {
	t.Helper()
	if err := os.Symlink(target, name); err != nil {
		t.Fatal(err)
	}
}

func TestAMachineWhoseRecordsAreReachedThroughALinkRegistersNothing(t *testing.T) {
	t.Parallel()
	root, data := machine(t)
	mkdir(t, filepath.Join(root, "elsewhere"))
	link(t, filepath.Join(root, "elsewhere"), data)
	if err := Register(data, filepath.Join(root, "w")); err == nil {
		t.Error("registered")
	}
	if _, err := os.Lstat(filepath.Join(root, "elsewhere", registryFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the registry was written: %v", err)
	}
}

func TestAWorkspaceReachedThroughALinkIsRefused(t *testing.T) {
	t.Parallel()
	root, data := machine(t)
	mkdir(t, filepath.Join(root, "real"))
	link(t, filepath.Join(root, "real"), filepath.Join(root, "link"))
	selectOn(t, data, filepath.Join(root, "link"))
	if opened, err := Restore(data, "", ""); err == nil {
		t.Errorf("selected %q", opened)
	}
	if opened, err := Restore(data, filepath.Join(root, "link"), ""); err == nil {
		t.Errorf("named %q", opened)
	}
}

func TestARegistryReachedThroughALinkIsNotRead(t *testing.T) {
	t.Parallel()
	root, data := machine(t)
	mkdir(t, data)
	target := filepath.Join(root, "elsewhere.json")
	write(t, target, "[]")
	registry := filepath.Join(data, registryFile)
	link(t, target, registry)
	err := Register(data, filepath.Join(root, "workspace"))
	problem, ok := errors.AsType[*RegistryError](err)
	if !ok || problem.Path != registry {
		t.Fatalf("registered: %v", err)
	}
	if path, ok := errors.AsType[*base.PathProblem](err); !ok || path.Kind != base.PathLink {
		t.Errorf("refused for %v", err)
	}
	if text, _ := os.ReadFile(target); string(text) != "[]" {
		t.Errorf("the target became %s", text)
	}
}
