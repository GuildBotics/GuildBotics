//go:build unix

package base

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestADirectoryIsReachedThroughDirectoriesOnly(t *testing.T) {
	t.Parallel()
	root, err := NormalizePath(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(root, "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(root, "file"), "")
	if err := os.Symlink(real, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		path    string
		missing bool
		want    PathProblemKind // 0: the path itself
	}{
		{"real", false, 0},
		{"real/new/deeper", true, 0},
		{"real/new", false, PathMissing},
		{"link/new", true, PathLink},
		{"file", true, PathUnavailable},
		{"link", true, PathLink},
	} {
		path := filepath.Join(root, c.path)
		got, err := HostDirectory(path, c.missing)
		var problem *PathProblem
		switch {
		case c.want == 0 && (err != nil || got != path):
			t.Errorf("%s is %q, %v", c.path, got, err)
		case c.want != 0 && (!errors.As(err, &problem) || problem.Kind != c.want):
			t.Errorf("%s answered %q, %v; want problem %d", c.path, got, err, c.want)
		}
	}
	// One its owner cannot read is not opened, as in the Python version;
	// root reads it regardless.
	if err := os.Chmod(real, 0o300); err != nil {
		t.Fatal(err)
	}
	_, unreadable := HostDirectory(real, false)
	if err := os.Chmod(real, 0o700); err != nil {
		t.Fatal(err)
	}
	var problem *PathProblem
	if os.Geteuid() != 0 && (!errors.As(unreadable, &problem) || problem.Kind != PathUnavailable) {
		t.Errorf("an unreadable directory answered %v", unreadable)
	}
}

func TestHostFilesAreOpenedWithoutFollowingLinks(t *testing.T) {
	t.Parallel()
	root, err := NormalizePath(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(root, "real", "f"), "data")
	for _, link := range [][2]string{{"real", "dir-link"}, {"real/f", "real/file-link"}} {
		if err := os.Symlink(filepath.Join(root, link[0]), filepath.Join(root, link[1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(root, "real", "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(filepath.Join(root, "real", "fifo"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		path, want string
		present    bool
		problem    PathProblemKind
	}{
		{"real/f", "data", true, 0},
		{"real/missing", "", false, 0},
		{"missing/f", "", false, 0},
		{"real/file-link", "", false, PathLink},
		{"dir-link/f", "", false, PathLink},
		{"real/sub", "", false, PathUnavailable},
		{"real/fifo", "", false, PathUnavailable},
	} {
		data, present, err := ReadHostFileIfPresent(filepath.Join(root, c.path))
		var problem *PathProblem
		if string(data) != c.want || present != c.present ||
			c.problem == 0 && err != nil || c.problem != 0 && (!errors.As(err, &problem) || problem.Kind != c.problem) {
			t.Errorf("%s read %q, %v, %v", c.path, data, present, err)
		}
	}
	dir, err := OpenHostDirectory(filepath.Join(root, "real", "made", "deeper"), true)
	if err != nil {
		t.Fatal(err)
	}
	file, err := dir.OpenFile("new", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_ = file.Close()
	if mode, err := dir.Lstat("new"); err != nil || !mode.IsRegular() {
		t.Errorf("the made file is %v, %v", mode, err)
	}
	_ = dir.Close()
	if _, err := OpenHostDirectory(filepath.Join(root, "dir-link", "other"), true); err == nil {
		t.Error("a directory was reached through a link")
	}
	if _, err := os.Lstat(filepath.Join(root, "real", "other")); !os.IsNotExist(err) {
		t.Errorf("a directory was made through a link: %v", err)
	}
}

// A link stands in for the other names a directory has on a
// case-insensitive volume or through a mount.
func TestAPathIsWithinADirectoryUnderAnyOfItsNames(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	disk := filepath.Join(dir, "disk")
	root, alias := filepath.Join(disk, "root"), filepath.Join(dir, "alias")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "missing")
	for _, c := range []struct {
		path, root string
		want       bool
	}{
		{root, root, true},
		{filepath.Join(root, "new", "backup"), root, true},
		{filepath.Join(alias, "new", "backup"), root, true},
		{filepath.Join(missing, "new"), missing, true},
		{alias, disk, true},
		{filepath.Join(alias, "new"), disk, true},
		{alias, dir, true},
		{root + "-2", root, false},
		{disk, alias, false},
		{dir, root, false},
	} {
		if got := PathWithin(c.path, c.root); got != c.want {
			t.Errorf("PathWithin(%q, %q) = %t", c.path, c.root, got)
		}
	}
}
