package base

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// osAlias is the spelling NormalizePath gives an existing plain path.
func osAlias(t *testing.T, path string) string {
	t.Helper()
	if runtime.GOOS == "darwin" {
		for _, alias := range []string{"/tmp", "/var", "/etc"} {
			if path == alias || len(path) > len(alias) && path[:len(alias)+1] == alias+"/" {
				return "/private" + path
			}
		}
	}
	return path
}

func TestANameIsAbsolutePlainAndClimbsNowhere(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sep := string(filepath.Separator)
	if got, err := NormalizePath(dir+sep+"a"+sep+"."+sep+"b"+sep+sep+"c", ""); err != nil ||
		got != osAlias(t, filepath.Join(dir, "a", "b", "c")) {
		t.Errorf("the plain name is %q, %v", got, err)
	}
	home := filepath.Join(dir, "home")
	if got, err := NormalizePath("~"+sep+"w", home); err != nil || got != osAlias(t, filepath.Join(home, "w")) {
		t.Errorf("~/w is %q, %v", got, err)
	}
	for _, c := range []struct{ path, home string }{
		{dir + sep + "x" + sep + ".." + sep + "y", ""},
		{"~" + sep + ".." + sep + "y", home},
		{dir + sep + "a\x00", ""},
		{"a" + sep + "b", ""},
		{"~" + sep + "w", ""}, // no home to expand it to
	} {
		var problem *PathProblem
		if _, err := NormalizePath(c.path, c.home); !errors.As(err, &problem) || problem.Kind != PathInvalid {
			t.Errorf("%q is accepted: %v", c.path, err)
		}
	}
}

func TestTheOSLinksAtTheTopAreSpelledAsWhatTheyName(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "darwin" {
		t.Skip("only macOS puts links at the top")
	}
	for path, want := range map[string]string{"/var/a": "/private/var/a", "/tmp": "/private/tmp", "/tmpx": "/tmpx"} {
		if got, err := NormalizePath(path, ""); err != nil || got != want {
			t.Errorf("%s is %q, %v; want %s", path, got, err, want)
		}
	}
}

func TestCanonicalizeResolvesLinksAsTheOSSpellsThem(t *testing.T) {
	t.Parallel()
	root, err := Canonicalize(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(root, "Real")
	writeTestFile(t, filepath.Join(real, "f"), "")
	t.Run("symlink", func(t *testing.T) {
		if err := os.Symlink(real, filepath.Join(root, "link")); err != nil {
			t.Skipf("no links here: %v", err)
		}
		if got, err := Canonicalize(filepath.Join(root, "link", "f")); err != nil || got != filepath.Join(real, "f") {
			t.Errorf("through the link: %q, %v", got, err)
		}
	})
	if _, err := os.Stat(filepath.Join(root, "real")); err == nil && runtime.GOOS != "linux" {
		// A case-insensitive volume: the name is spelled as on disk.
		if got, err := Canonicalize(filepath.Join(root, "real")); err != nil || got != real {
			t.Errorf("the name is spelled %q, %v", got, err)
		}
	}
	if _, err := Canonicalize(filepath.Join(root, "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a missing name answered %v", err)
	}
	if _, err := Canonicalize("relative"); err == nil {
		t.Error("a relative name was resolved against the working directory")
	}
}
