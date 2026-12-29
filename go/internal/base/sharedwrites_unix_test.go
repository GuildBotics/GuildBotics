//go:build unix

package base

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"

	"guildbotics/go/internal/base/basetest"
)

func TestAResolvedPathFollowsTheLinksOfItsExistingAncestors(t *testing.T) {
	t.Parallel()
	dir, err := Canonicalize(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	symlink := func(target, name string) {
		t.Helper()
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	missing := filepath.Join(dir, "missing")
	symlink(missing, "broken")
	if got, err := ResolvedPath(filepath.Join(dir, "broken", "child")); err != nil || got != filepath.Join(missing, "child") {
		t.Errorf("through a dangling link: %q, %v", got, err)
	}
	symlink("cycle", "cycle")
	if got, err := ResolvedPath(filepath.Join(dir, "cycle")); err == nil {
		t.Errorf("a cycle resolved to %q", got)
	}
	writeTestFile(t, filepath.Join(dir, "regular"), "file")
	// Linux's realpath refuses a file as a directory; macOS's resolves
	// "file/.." by spelling, for Rust's canonicalize as for Canonicalize.
	for link, target := range map[string]string{"bad-parent": "regular/..", "bad-directory": "regular/"} {
		symlink(target, link)
		if got, err := ResolvedPath(filepath.Join(dir, link)); runtime.GOOS == "linux" && !errors.Is(err, syscall.ENOTDIR) {
			t.Errorf("%s resolved to %q, %v", link, got, err)
		}
	}
}

// A name outside for a shared file would be written without its lock.
func TestAnAliasOfASharedFileIsNotWritten(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writes := sharedWritesAt(dir)
	state := filepath.Join(writes.Workspace, ".guildbotics", "state")
	if err := os.MkdirAll(state, 0o777); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"alias": state, "alias.jsonl": filepath.Join(state, "new.jsonl")} {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{filepath.Join(dir, "alias", "new.jsonl"), filepath.Join(dir, "alias.jsonl")} {
		if err := writes.At(path, func(w *Writer) error { return w.AppendText(path, "{}\n") }); err == nil {
			t.Errorf("%s was written", path)
		}
		if exists(filepath.Join(state, "new.jsonl")) {
			t.Fatalf("%s wrote the shared file", path)
		}
	}
}

// Another name of the area's own directory is the area: a shared file under
// it takes the locks, and neither a link below it nor a ".." is followed.
func TestAnAliasOfTheAreaItselfKeepsItsLocksAndRefusals(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writes := sharedWritesAt(dir)
	area, alias := filepath.Join(writes.Workspace, ".guildbotics"), filepath.Join(dir, "alias")
	writeTestFile(t, filepath.Join(area, "state", "a"), "old")
	for link, target := range map[string]string{alias: area, filepath.Join(area, "state", "link"): filepath.Join(area, "state")} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path string) error {
		return writes.At(path, func(w *Writer) error { return w.WriteText(path, "new") })
	}
	release := holdRootLock(t, writes.Workspace)
	if err := write(alias + "/state/a"); !isBusy(err) {
		t.Errorf("without the workspace's lock: %v", err)
	}
	release()
	if err := write(alias + "/state/link/a"); !IsManagedLink(err) {
		t.Errorf("through a link below: %v", err)
	}
	for _, path := range []string{area + "/state/link/../a", alias + "/state/link/../a"} {
		err := writes.At(path, func(*Writer) error {
			t.Errorf("%s was let in", path)
			return nil
		})
		if problem, ok := errors.AsType[*PathProblem](err); !ok || problem.Kind != PathInvalid || problem.Path != path {
			t.Errorf("%s answered %v", path, err)
		}
	}
	if got := readText(t, filepath.Join(area, "state", "a")); got != "old" {
		t.Errorf("a refused write left %q", got)
	}
	if err := write(alias + "/state/a"); err != nil || readText(t, filepath.Join(area, "state", "a")) != "new" {
		t.Errorf("under the locks: %v", err)
	}
}

// A path spelled under the workspace is the workspace's, though a link in it
// leads to the identity's area, which is looked at first.
func TestASpelledPathIsNotTakenForTheAreaItsLinkLeadsTo(t *testing.T) {
	t.Parallel()
	writes := sharedWritesAt(t.TempDir())
	target := filepath.Join(writes.Identity, ".guildbotics")
	writeTestFile(t, filepath.Join(target, "state", "a"), "kept")
	config := filepath.Join(writes.Workspace, ".guildbotics", "config")
	if err := os.MkdirAll(config, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(config, "link")); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(config, "link", "state", "a")
	if err := writes.At(path, func(w *Writer) error { return w.WriteText(path, "new") }); !IsManagedLink(err) {
		t.Errorf("answered %v", err)
	}
	if got := readText(t, filepath.Join(target, "state", "a")); got != "kept" {
		t.Errorf("the identity's file holds %q", got)
	}
}

func TestNoChangeReplacesOrRemovesANameOutsideThatLeadsInside(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writes := sharedWritesAt(dir)
	state, outside := filepath.Join(writes.Workspace, ".guildbotics", "state"), filepath.Join(dir, "outside")
	writeTestFile(t, filepath.Join(state, "a.json"), "1")
	writeTestFile(t, filepath.Join(state, "tree", "x"), "")
	if err := os.Mkdir(outside, 0o777); err != nil {
		t.Fatal(err)
	}
	path, tree := filepath.Join(state, "external", "a.json"), filepath.Join(state, "external", "tree")
	for link, target := range map[string]string{
		filepath.Join(state, "external"): outside,
		filepath.Join(outside, "a.json"): filepath.Join(state, "a.json"),
		filepath.Join(outside, "tree"):   filepath.Join(state, "tree"),
	} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	for name, change := range everyChange(path, tree) {
		if err := writes.Transaction(change); !IsManagedLink(err) {
			t.Errorf("%s: answered %v", name, err)
		}
		for _, link := range []string{path, tree} {
			if info, err := os.Lstat(link); err != nil || info.Mode()&fs.ModeSymlink == 0 {
				t.Fatalf("%s: %s is no longer the link: %v", name, link, err)
			}
		}
	}
}

func TestNoChangeIsMadeThroughAPathWhoseParentIsAmbiguous(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writes := sharedWritesAt(dir)
	state, outside := filepath.Join(writes.Workspace, ".guildbotics", "state"), filepath.Join(dir, "outside")
	writeTestFile(t, filepath.Join(state, "a.json"), "1")
	writeTestFile(t, filepath.Join(state, "tree", "x"), "")
	if err := os.MkdirAll(filepath.Join(outside, "deep"), 0o777); err != nil {
		t.Fatal(err)
	}
	// By spelling "link/.." is state; to the OS it is outside.
	for link, target := range map[string]string{
		filepath.Join(state, "link"):     filepath.Join(outside, "deep"),
		filepath.Join(outside, "a.json"): filepath.Join(state, "a.json"),
		filepath.Join(outside, "tree"):   filepath.Join(state, "tree"),
	} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	for name, change := range everyChange(state+"/link/../a.json", state+"/link/../tree") {
		var problem *PathProblem
		if err := writes.Transaction(change); !errors.As(err, &problem) || problem.Kind != PathInvalid {
			t.Errorf("%s answered %v", name, err)
		}
		for _, link := range []string{"a.json", "tree"} {
			if info, err := os.Lstat(filepath.Join(outside, link)); err != nil || info.Mode()&fs.ModeSymlink == 0 {
				t.Fatalf("%s: the outside %s is no longer the link: %v", name, link, err)
			}
		}
		if got := readText(t, filepath.Join(state, "a.json")); got != "1" {
			t.Fatalf("%s: the file holds %q", name, got)
		}
	}
}

const unreadableRole = "unreadable-ancestor"

func init() {
	// The scenario in a process without the privilege to read anything.
	testRoles[unreadableRole] = func() int {
		dir, err := os.MkdirTemp("", "gb-unreadable")
		if err == nil {
			defer os.RemoveAll(dir)
			err = unreadableStopsBeforeWriting(dir)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	}
}

func TestAnUnreadableAncestorOrFileStopsBeforeWriting(t *testing.T) {
	t.Parallel()
	if os.Geteuid() != 0 {
		if err := unreadableStopsBeforeWriting(t.TempDir()); err != nil {
			t.Fatal(err)
		}
		return
	}
	// Root reads anything: the scenario runs where it cannot.
	cmd := basetest.Command(t, dropPrivilegesRole, basetest.NewEnv(t).With(nextRole, unreadableRole))
	unprivileged(cmd)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}

func unreadableStopsBeforeWriting(dir string) error {
	writes := sharedWritesAt(dir)
	state := filepath.Join(writes.Workspace, ".guildbotics", "state")
	locked := filepath.Join(state, "locked")
	if err := os.MkdirAll(locked, 0o777); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(state, "regular"), []byte("file"), 0o644); err != nil {
		return err
	}
	if err := os.Chmod(locked, 0); err != nil {
		return err
	}
	for path, want := range map[string]error{
		filepath.Join(locked, "child", "a.json"):  fs.ErrPermission,
		filepath.Join(state, "regular", "a.json"): syscall.ENOTDIR,
	} {
		err := writes.At(path, func(w *Writer) error { return w.WriteJSON(path, 1) })
		if isBusy(err) || !errors.Is(err, want) {
			return fmt.Errorf("%s answered %v, want %v", path, err, want)
		}
	}
	if err := os.Chmod(locked, 0o755); err != nil {
		return err
	}
	if exists(filepath.Join(locked, "child")) {
		return errors.New("the unreadable directory was written")
	}
	unreadable := filepath.Join(state, "unreadable.json")
	if err := os.WriteFile(unreadable, []byte("{}"), 0); err != nil {
		return err
	}
	refused := writes.At(unreadable, func(w *Writer) error {
		if _, err := w.UpdateText(unreadable, func(*string) (*string, error) { panic("apply must not run") }); err == nil {
			return errors.New("an unreadable file was updated as text")
		}
		if _, _, err := w.UpdateJSON(unreadable, func(any, bool) (any, bool, error) { panic("apply must not run") }); err == nil {
			return errors.New("an unreadable file was updated as JSON")
		}
		return nil
	})
	if err := os.Chmod(unreadable, 0o644); err != nil {
		return err
	}
	if refused != nil {
		return refused
	}
	if data, err := os.ReadFile(unreadable); err != nil || string(data) != "{}" {
		return fmt.Errorf("the unreadable file holds %q, %v", data, err)
	}
	return nil
}
