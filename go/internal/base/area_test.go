package base

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base/basetest"
)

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
			basetest.Link(t, target, filepath.Join(state, "link"), linked.directory)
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
	basetest.Link(t, disk, string(area), true)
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

// An area not made yet is missing, and made by the first write, also in a
// workspace reached through a link; a link that leads nowhere above it is told
// apart, and nothing is made where it leads.
func TestAnAreaIsMadeBelowWhatExists(t *testing.T) {
	t.Parallel()
	for name, made := range map[string]struct {
		workspace string // under the root, where link leads to disk
		target    string // of the link
		file      string // where the write lands; none when it is refused
	}{
		"a missing workspace":              {"new/workspace", "disk", "new/workspace/.guildbotics/state/file"},
		"a linked workspace":               {"link", "disk", "disk/.guildbotics/state/file"},
		"a workspace under a link":         {"link/new", "disk", "disk/new/.guildbotics/state/file"},
		"a workspace linked nowhere":       {"link", "nowhere", ""},
		"a workspace under a dangling one": {"link/new", "nowhere", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			if err := os.Mkdir(filepath.Join(root, "disk"), 0o777); err != nil {
				t.Fatal(err)
			}
			basetest.Link(t, filepath.Join(root, made.target), filepath.Join(root, "link"), true)
			area := WorkspaceArea(filepath.Join(root, filepath.FromSlash(made.workspace)))
			file := filepath.Join(string(area), "state", "file")
			_, _, read := area.ReadIfPresent(file)
			written := area.Write(file, []byte("new"))
			if made.file != "" {
				if read != nil || written != nil {
					t.Fatalf("read: %v, written: %v", read, written)
				}
				if text := readText(t, filepath.Join(root, filepath.FromSlash(made.file))); text != "new" {
					t.Errorf("the file holds %q", text)
				}
				return
			}
			for _, err := range []error{read, written} {
				problem, ok := errors.AsType[*PathProblem](err)
				if !ok || problem.Path != filepath.Join(root, "link") || errors.Is(err, fs.ErrNotExist) {
					t.Errorf("the link is told as %v", err)
				}
			}
			if exists(filepath.Join(root, "nowhere")) {
				t.Error("the link's target was made")
			}
		})
	}
}

// A root that is a link has its shared lock where the link leads, and none
// where it leads nowhere: the lock would make the directory the link misses,
// and later writes would land there.
func TestASharedLockIsNotMadeWhereItsRootLeadsNowhere(t *testing.T) {
	t.Parallel()
	for _, linked := range []string{"identity", "workspace"} {
		t.Run(linked, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writes, disk := sharedWritesAt(root), filepath.Join(root, "disk")
			basetest.Link(t, disk, filepath.Join(root, linked), true)
			file := filepath.Join(root, linked, ".guildbotics", "state", "file")
			write := func() error {
				return writes.At(file, func(w *Writer) error { return w.WriteText(file, "new") })
			}
			if err := write(); err == nil || errors.Is(err, fs.ErrNotExist) || exists(disk) {
				t.Errorf("without the disk: %v", err)
			}
			if err := os.Mkdir(disk, 0o777); err != nil {
				t.Fatal(err)
			}
			if err := write(); err != nil {
				t.Fatal(err)
			}
			if text := readText(t, filepath.Join(disk, ".guildbotics", "state", "file")); text != "new" {
				t.Errorf("the file holds %q", text)
			}
		})
	}
}

// An empty directory that cannot be read and a file that cannot be written are
// removed with the directory, and what a link in it leads to is kept.
func TestRemovingADirectoryTakesItsLinksAndProtectedEntries(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	area := WorkspaceArea(root)
	removed := filepath.Join(string(area), "state", "removed")
	writeTestFiles(t, root, "outside/file", "kept", ".guildbotics/state/removed/file", "gone")
	directory := filepath.Join(removed, "directory")
	if err := errors.Join(os.Mkdir(directory, 0o777), os.Chmod(directory, 0), os.Chmod(filepath.Join(removed, "file"), 0o444)); err != nil {
		t.Fatal(err)
	}
	basetest.Link(t, filepath.Join(root, "outside"), filepath.Join(removed, "link"), true)
	if err := area.RemoveAll(removed); err != nil || exists(removed) {
		t.Errorf("the directory is left: %v", err)
	}
	if text := readText(t, filepath.Join(root, "outside", "file")); text != "kept" {
		t.Errorf("the linked file became %q", text)
	}
}
