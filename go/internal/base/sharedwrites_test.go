package base

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"guildbotics/go/internal/base/basetest"
)

// sharedWritesAt writes under root/identity and root/workspace, waiting
// briefly for another writer.
func sharedWritesAt(root string) *SharedWrites {
	writes := NewSharedWrites(filepath.Join(root, "identity"), filepath.Join(root, "workspace"))
	writes.Timeout = 40 * time.Millisecond
	return writes
}

func isBusy(err error) bool {
	var busy *SharedWriteBusyError
	return errors.As(err, &busy)
}

// holdRootLock holds root's shared-write lock for the rest of the test or
// until the returned release.
func holdRootLock(t *testing.T, root string) func() {
	t.Helper()
	lock, err := holdSharedWrite(root, 0)
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	release := func() { once.Do(lock.Release) }
	t.Cleanup(release)
	return release
}

func readText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func TestLocalAndUnselectedFilesDoNotWaitButSharedFilesDo(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writes := sharedWritesAt(dir)
	holdRootLock(t, writes.Identity)
	local := filepath.Join(dir, "elsewhere", "a")
	for _, path := range []string{filepath.Join(writes.Workspace, ".guildbotics", "local", "a"), local} {
		if err := writes.At(path, func(w *Writer) error { return w.WriteText(path, "local") }); err != nil {
			t.Errorf("%s: %v", path, err)
		}
	}
	path := filepath.Join(writes.Workspace, ".guildbotics", "config", "a")
	if err := writes.At(local, func(w *Writer) error { return w.WriteText(path, "bypass") }); err == nil {
		t.Error("a writer for a local path wrote a shared one")
	}
	if err := writes.At(path, func(w *Writer) error { return w.WriteText(path, "shared") }); !isBusy(err) {
		t.Errorf("a shared write answered %v", err)
	}
	if exists(path) {
		t.Error("the shared file was written")
	}
	if exists(filepath.Join(writes.Workspace, ".guildbotics", sharedWriteLock)) {
		t.Error("the workspace lock was tried before the identity lock was held")
	}
	writes.Workspace = ""
	if err := writes.At(path, func(w *Writer) error { return w.WriteText(path, "unselected") }); err != nil {
		t.Errorf("an unselected workspace's file: %v", err)
	}
	identity := filepath.Join(writes.Identity, ".guildbotics", "config", "a")
	if err := writes.At(identity, func(*Writer) error { return nil }); !isBusy(err) {
		t.Errorf("an identity file answered %v", err)
	}
}

func TestLockOrderScopeAndReleaseAreExplicit(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writes := sharedWritesAt(dir)
	release := holdRootLock(t, writes.Workspace)
	if err := writes.Transaction(func(*Writer) error { return nil }); !isBusy(err) {
		t.Errorf("a transaction answered %v", err)
	}
	// Failing to take the second lock released the first.
	identity, err := AcquireIdentityLock(writes.Identity, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer identity.Release()
	release()
	workspace, err := identity.Workspace(writes.Workspace, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := workspace.Writer().WriteText(filepath.Join(dir, "wrong", "config", "a"), "x"); err == nil {
		t.Error("a write outside the held roots was made")
	}
	if err := workspace.Writer().WriteText(filepath.Join(writes.Workspace, ".guildbotics", "state", "a"), "x"); err != nil {
		t.Error(err)
	}
	workspace.Release()
	// Equal identity and workspace roots reuse the lock without taking it again.
	same, err := identity.Workspace(writes.Identity, 0)
	if err != nil {
		t.Fatal(err)
	}
	same.Release()
}

func TestClosureUpdatesPreserveEveryConcurrentIncrementAndDelete(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	path := filepath.Join(root, "workspace", ".guildbotics", "state", "count.json")
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			writes := sharedWritesAt(root)
			writes.Timeout = 3 * time.Second
			for range 8 {
				err := writes.At(path, func(w *Writer) error {
					_, _, err := w.UpdateJSON(path, func(old any, _ bool) (any, bool, error) {
						n, _ := old.(uint64)
						time.Sleep(time.Microsecond)
						return n + 1, true, nil
					})
					return err
				})
				if err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	if got := readText(t, path); got != "32\n" {
		t.Fatalf("the count is %q", got)
	}
	err := sharedWritesAt(root).At(path, func(w *Writer) error {
		before, err := os.Stat(path)
		if err != nil {
			return err
		}
		if _, err := w.UpdateText(path, func(old *string) (*string, error) {
			if old == nil || *old != "32\n" {
				return nil, fmt.Errorf("the update got %v", old)
			}
			return old, nil
		}); err != nil {
			return err
		}
		if after, err := os.Stat(path); err != nil || !os.SameFile(before, after) {
			return fmt.Errorf("identical text was replaced: %v", err)
		}
		if _, _, err := w.UpdateJSON(path, func(any, bool) (any, bool, error) { return nil, false, nil }); err != nil {
			return err
		}
		for _, text := range []string{"a", "b"} {
			if err := w.AppendText(path, text); err != nil {
				return err
			}
		}
		if got := readText(t, path); got != "ab" {
			return fmt.Errorf("appending made %q", got)
		}
		return w.Delete(path)
	})
	if err != nil {
		t.Fatal(err)
	}
	if exists(path) {
		t.Error("the file was not deleted")
	}
}

func TestInvalidJSONAndClosureFailureLeaveTheOriginalBytes(t *testing.T) {
	t.Parallel()
	writes := sharedWritesAt(t.TempDir())
	path := filepath.Join(writes.Workspace, ".guildbotics", "state", "a")
	err := writes.At(path, func(w *Writer) error {
		if err := w.WriteText(path, "bad json"); err != nil {
			return err
		}
		if _, _, err := w.UpdateJSON(path, func(any, bool) (any, bool, error) {
			panic("invalid JSON must not call apply")
		}); err == nil {
			t.Error("invalid JSON was updated")
		}
		if _, err := w.UpdateText(path, func(*string) (*string, error) { return nil, errors.New("apply failed") }); err == nil {
			t.Error("a failed update succeeded")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := readText(t, path); got != "bad json" {
		t.Errorf("the file holds %q", got)
	}
}

const contenderRoot = "GB_TEST_SHARED_LOCK_ROOT"

func init() {
	// Another process, contending for the locks under contenderRoot.
	testRoles["shared-write-contender"] = func() int {
		err := sharedWritesAt(os.Getenv(contenderRoot)).Transaction(func(*Writer) error { return nil })
		if !isBusy(err) {
			fmt.Fprintf(os.Stderr, "the contender's transaction answered %v\n", err)
			return 1
		}
		return 0
	}
}

func TestAnotherProcessObservesTheSameLock(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	identity, err := AcquireIdentityLock(sharedWritesAt(dir).Identity, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer identity.Release()
	cmd := basetest.Command(t, "shared-write-contender", basetest.NewEnv(t).With(contenderRoot, dir))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("%v: %s", err, out)
	}
}

// everyChange is every way a writer changes path (tree for the removal of
// a directory), by name.
func everyChange(path, tree string) map[string]func(*Writer) error {
	return map[string]func(*Writer) error{
		"WriteBytes": func(w *Writer) error { return w.WriteBytes(path, []byte("x")) },
		"WriteText":  func(w *Writer) error { return w.WriteText(path, "x") },
		"WriteJSON":  func(w *Writer) error { return w.WriteJSON(path, 1) },
		"Delete":     func(w *Writer) error { return w.Delete(path) },
		"RemoveTree": func(w *Writer) error { return w.RemoveTree(tree) },
		"AppendText": func(w *Writer) error { return w.AppendText(path, "x") },
		"UpdateText": func(w *Writer) error {
			_, err := w.UpdateText(path, func(*string) (*string, error) { return new("x"), nil })
			return err
		},
		"UpdateJSON": func(w *Writer) error {
			_, _, err := w.UpdateJSON(path, func(any, bool) (any, bool, error) { return 1, true, nil })
			return err
		},
	}
}

func TestEveryChangeWaitsForTheOtherWriterAndSucceedsAlone(t *testing.T) {
	t.Parallel()
	writes := sharedWritesAt(t.TempDir())
	state := filepath.Join(writes.Workspace, ".guildbotics", "state")
	path, tree := filepath.Join(state, "a.json"), filepath.Join(state, "tree")
	local := filepath.Join(writes.Workspace, ".guildbotics", "local", "a")
	release := holdRootLock(t, writes.Identity)
	for name, change := range everyChange(path, tree) {
		called := false
		err := writes.At(path, func(w *Writer) error {
			called = true
			return change(w)
		})
		if !isBusy(err) || called {
			t.Errorf("%s: answered %v, called %v while waiting", name, err, called)
		}
		// A writer for a device-local path cannot reach a shared one.
		if err := writes.At(local, change); err == nil {
			t.Errorf("%s: wrote through a local writer", name)
		}
		if exists(path) || exists(tree) {
			t.Errorf("%s: changed the file", name)
		}
	}
	release()
	for name, change := range everyChange(path, tree) {
		writeTestFile(t, filepath.Join(tree, "child", "x"), "")
		writeTestFile(t, path, "1")
		if err := writes.At(path, change); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	err := writes.At(path, func(w *Writer) error {
		if err := w.WriteText(path, "a"); err != nil {
			return err
		}
		_, err := w.UpdateText(path, func(*string) (*string, error) { return nil, nil })
		return err
	})
	if err != nil || exists(path) {
		t.Errorf("a rewrite answering nothing left the file: %v", err)
	}
}

func TestASharedTargetUnderAMissingParentStaysLockedAndIsCreatedAfter(t *testing.T) {
	t.Parallel()
	writes := sharedWritesAt(t.TempDir())
	path := filepath.Join(writes.Workspace, ".guildbotics", "state", "new", "thing.json")
	if relative, shared, err := SharedRelativePath(path, writes.Workspace); err != nil || !shared ||
		relative != filepath.Join("state", "new", "thing.json") {
		t.Errorf("the shared name is %q, %v, %v", relative, shared, err)
	}
	writeJSON := func(w *Writer) error { return w.WriteJSON(path, 1) }
	release := holdRootLock(t, writes.Identity)
	if err := writes.At(path, writeJSON); !isBusy(err) {
		t.Errorf("the write answered %v", err)
	}
	if exists(filepath.Dir(path)) {
		t.Error("the parent was made while waiting")
	}
	release()
	if err := writes.At(path, writeJSON); err != nil {
		t.Fatal(err)
	}
	err := writes.At(path, func(w *Writer) error {
		_, _, err := w.UpdateJSON(path, func(old any, _ bool) (any, bool, error) { return old.(uint64) + 1, true, nil })
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := readText(t, path); got != "2\n" {
		t.Errorf("the file holds %q", got)
	}
}
