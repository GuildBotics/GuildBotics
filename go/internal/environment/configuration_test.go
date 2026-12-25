package environment

import (
	"os"
	"path/filepath"
	"testing"
)

// deviceBeside is a device whose data and identities are beside workspace.
func deviceBeside(workspace string) Host {
	beside := filepath.Join(workspace, "device")
	return Host{
		Data: filepath.Join(beside, "data"), Package: filepath.Join(beside, "package"),
		IdentityRoot: filepath.Join(beside, "identity"),
	}
}

func TestAWorkspaceWithoutAConfigurationGivesAnEmptyCopy(t *testing.T) {
	t.Parallel()
	workspace := t.TempDir()
	copied, err := CopyConfiguration(deviceBeside(workspace), workspace)
	if err != nil {
		t.Fatal(err)
	}
	defer copied.Close()
	if exists(copied.Path()) {
		t.Error("an empty configuration was copied")
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
