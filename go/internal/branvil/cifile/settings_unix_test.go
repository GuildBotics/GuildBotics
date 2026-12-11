//go:build unix

package cifile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTheFileKeepsItsPermissionsAndItsLink(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	real := filepath.Join(dir, "real.toml")
	writeFile(t, real, "[ci]\n")
	must(t, os.Chmod(real, 0o640))
	link := filepath.Join(dir, "config.toml")
	must(t, os.Symlink(real, link))
	must(t, newControl(link).SetCIEnabled(AutoRunner, true))
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the link is replaced: %v", err)
	}
	if text := readFile(t, real); !strings.Contains(text, "ci_enabled = true") {
		t.Errorf("the linked file is %q", text)
	}
	info, err := os.Stat(real)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o640 {
		t.Errorf("the file's mode is %v", info.Mode())
	}
}
