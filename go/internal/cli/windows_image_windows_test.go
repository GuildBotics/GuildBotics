package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWindowsImageTemporaryDirectory(t *testing.T) {
	root := t.TempDir()
	t.Setenv("TMP", root)
	dir := t.TempDir()
	got, err := windowsImportTemp(dir)
	if err != nil || !strings.EqualFold(filepath.Clean(got), dir) || !strings.EqualFold(filepath.Clean(os.TempDir()), dir) {
		t.Fatal(got, err)
	}
}
