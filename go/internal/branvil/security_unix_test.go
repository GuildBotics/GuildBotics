//go:build unix

package branvil_test

import (
	"os"
	"path/filepath"
	"testing"

	"guildbotics/go/internal/branvil/branviltest"
)

func TestTheDataDirectoryIsOwnerOnly(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	info, err := os.Stat(w.Data)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o700 {
		t.Errorf("the data directory's mode: %o", mode)
	}
	// The cursor key is made per process, and the owner has no token file.
	if _, err := os.Stat(filepath.Join(w.Data, "secrets")); !os.IsNotExist(err) {
		t.Errorf("secrets: %v", err)
	}
}
