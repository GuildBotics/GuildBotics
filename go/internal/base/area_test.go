package base

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// linkTo makes link lead to target: on Windows a directory's is a junction,
// which takes no privilege.
func linkTo(t *testing.T, target, link string, directory bool) {
	t.Helper()
	var err error
	if directory && runtime.GOOS == "windows" {
		err = exec.CommandContext(t.Context(), "cmd", "/c", "mklink", "/J", link, target).Run()
	} else {
		err = os.Symlink(target, link)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// areaOperations are what an area does with the file at path, each failing as
// a whole.
func areaOperations(area Area, path string) map[string]func() error {
	other := filepath.Join(string(area), "state", "other")
	return map[string]func() error{
		"Stat":        func() error { _, err := area.Stat(path); return err },
		"Read":        func() error { _, _, err := area.ReadIfPresent(path); return err },
		"ReadDir":     func() error { _, err := area.ReadDir(path); return err },
		"Write":       func() error { return area.Write(path, []byte("new")) },
		"OpenFile":    func() error { return discard(area.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)) },
		"MkdirAll":    func() error { return area.MkdirAll(filepath.Join(path, "made"), 0o777) },
		"HoldLock":    func() error { return release(area.HoldLock(path, time.Millisecond)) },
		"TryLock":     func() error { return release(area.TryLock(path)) },
		"Remove":      func() error { return area.Remove(path) },
		"RemoveAll":   func() error { return area.RemoveAll(path) },
		"Rename":      func() error { return area.Rename(path, filepath.Join(string(area), "state", "moved")) },
		"Rename onto": func() error { return area.Rename(other, path) },
	}
}

func discard(file *os.File, err error) error {
	if file != nil {
		_ = file.Close()
	}
	return err
}

func release(lock *FileLock, err error) error {
	if lock != nil {
		lock.Release()
	}
	return err
}

// No operation goes through a link below the area, at the end of the path or
// on the way, inside, outside or to nothing: each says it is one, which is
// not a missing file, and changes nothing.
func TestAnAreaRefusesEveryLinkBelowIt(t *testing.T) {
	t.Parallel()
	for name, linked := range map[string]struct {
		target    string // of the link state/link
		path      string // operated on
		directory bool
	}{
		"a file outside":        {"<root>/outside/file", "link", false},
		"a file inside":         {"<root>/.guildbotics/state/real/file", "link", false},
		"a relative file":       {"real/file", "link", false},
		"no file":               {"<root>/nowhere", "link", false},
		"a directory outside":   {"<root>/outside", "link/file", true},
		"a directory inside":    {"<root>/.guildbotics/state/real", "link/file", true},
		"no directory":          {"<root>/nowhere", "link/file", true},
		"a directory at itself": {"<root>/outside", "link", true},
	} {
		if runtime.GOOS == "windows" && !linked.directory {
			continue // a link to a file takes a privilege
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			area := WorkspaceArea(root)
			state := filepath.Join(string(area), "state")
			writeTestFiles(t, root, "outside/file", "kept", ".guildbotics/state/real/file", "kept", ".guildbotics/state/other", "kept")
			target := linked.target
			if inside, ok := strings.CutPrefix(target, "<root>/"); ok {
				target = filepath.Join(root, filepath.FromSlash(inside))
			}
			linkTo(t, target, filepath.Join(state, "link"), linked.directory)
			for operation, run := range areaOperations(area, filepath.Join(state, filepath.FromSlash(linked.path))) {
				if err := run(); !IsManagedLink(err) || errors.Is(err, fs.ErrNotExist) {
					t.Errorf("%s: %v", operation, err)
				}
			}
			if _, err := os.Readlink(filepath.Join(state, "link")); err != nil {
				t.Errorf("the link: %v", err)
			}
			for _, file := range []string{filepath.Join(root, "outside", "file"), filepath.Join(state, "real", "file"), filepath.Join(state, "other")} {
				if text := readText(t, file); text != "kept" {
					t.Errorf("%s became %q", file, text)
				}
			}
			if exists(filepath.Join(root, "nowhere")) || exists(filepath.Join(state, "moved")) || exists(filepath.Join(root, "outside", "made")) {
				t.Error("a file was made")
			}
		})
	}
}

// The area itself may be a link, which has to lead somewhere: what is missing
// below it is missing, and is made there.
func TestAnAreaMayItselfBeALink(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	area, disk := WorkspaceArea(root), filepath.Join(root, "disk")
	if err := os.Mkdir(disk, 0o777); err != nil {
		t.Fatal(err)
	}
	linkTo(t, disk, string(area), true)
	file := filepath.Join(string(area), "state", "file")
	if _, found, err := area.ReadIfPresent(file); found || err != nil {
		t.Errorf("a missing file: %v, %v", found, err)
	}
	if err := area.Write(file, []byte("new")); err != nil {
		t.Fatal(err)
	}
	if text := readText(t, filepath.Join(disk, "state", "file")); text != "new" {
		t.Errorf("the file holds %q", text)
	}
	if err := os.RemoveAll(disk); err != nil {
		t.Fatal(err)
	}
	if _, _, err := area.ReadIfPresent(file); err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Errorf("where the disk is gone: %v", err)
	}
	if err := area.Write(file, []byte("new")); err == nil || exists(disk) {
		t.Errorf("written where the disk is gone: %v", err)
	}
}
