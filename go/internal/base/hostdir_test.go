package base

import (
	"io"
	"path/filepath"
	"slices"
	"testing"
)

func TestFilesAreRenamedAndRemovedOnlyUnderTheHeldDirectory(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTestFiles(t, root, "dir/new", "new", "dir/old", "old", "dir/sub/kept", "kept")
	dir, err := OpenHostDirectory(filepath.Join(root, "dir"), false)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	if err := dir.Rename("new", "old"); err != nil {
		t.Fatal(err)
	}
	if text := readText(t, filepath.Join(root, "dir/old")); text != "new" || exists(filepath.Join(root, "dir/new")) {
		t.Fatalf("the rename left old as %q", text)
	}
	if err := dir.Rename("old", "sub"); err == nil {
		t.Error("a file replaced a directory")
	}
	if err := dir.Remove("sub"); err == nil || !exists(filepath.Join(root, "dir/sub/kept")) {
		t.Errorf("removing a directory answered %v", err)
	}
	for _, name := range []string{"../dir/old", "sub/kept", ""} {
		if dir.Remove(name) == nil || dir.Rename("old", name) == nil {
			t.Errorf("%q, not a name in the directory, was used", name)
		}
	}
	file, err := dir.OpenRead("old")
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(file)
	file.Close()
	if string(data) != "new" || err != nil {
		t.Fatalf("read %q, %v", data, err)
	}
	if err := dir.Remove("old"); err != nil || exists(filepath.Join(root, "dir/old")) {
		t.Fatalf("remove answered %v", err)
	}
	entries, err := dir.ReadDir()
	if err != nil || len(entries) != 1 || entries[0].Name() != "sub" || !entries[0].IsDir() {
		t.Fatalf("the directory lists %v, %v", entries, err)
	}
}

func TestEntriesAreListedInByteOrder(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTestFiles(t, root, "é", "", "b", "", "_", "", "a", "")
	dir, err := OpenHostDirectory(root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	entries, err := dir.ReadDir()
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if want := []string{"_", "a", "b", "é"}; err != nil || !slices.Equal(names, want) {
		t.Errorf("listed %q, %v; want %q", names, err, want)
	}
}

func writeTestFiles(t *testing.T, root string, files ...string) {
	t.Helper()
	for i := 0; i+1 < len(files); i += 2 {
		writeTestFile(t, filepath.Join(root, files[i]), files[i+1])
	}
}
