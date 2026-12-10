//go:build unix

package base

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestALinkIsListedAndRemovedButNeverOpened(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTestFiles(t, root, "target", "kept")
	if err := os.Symlink(filepath.Join(root, "target"), filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(filepath.Join(root, "fifo"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir, err := OpenHostDirectory(root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	if file, err := dir.OpenRead("link"); err == nil {
		file.Close()
		t.Error("a link was opened")
	}
	// A FIFO opens at once, for the caller to see it is no regular file.
	file, err := dir.OpenRead("fifo")
	if err != nil {
		t.Fatal(err)
	}
	info, err := file.Stat()
	file.Close()
	if err != nil || info.Mode().IsRegular() {
		t.Errorf("the FIFO stats as %v, %v", info, err)
	}
	entries, err := dir.ReadDir()
	if err != nil || len(entries) != 3 || entries[1].Name() != "link" || entries[1].Type()&os.ModeSymlink == 0 {
		t.Fatalf("listed %v, %v", entries, err)
	}
	if err := dir.Remove("link"); err != nil || readText(t, filepath.Join(root, "target")) != "kept" ||
		exists(filepath.Join(root, "link")) {
		t.Errorf("removing the link answered %v", err)
	}
}
