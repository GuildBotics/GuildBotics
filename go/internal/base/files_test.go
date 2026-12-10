package base

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestAHeldLockMakesTheNextHolderWaitUntilItIsReleased(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "run", "x.lock")
	held, err := HoldLock(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	var timeout *LockTimeoutError
	if _, err := HoldLock(path, 30*time.Millisecond); !errors.As(err, &timeout) {
		t.Fatalf("a held lock answered %v", err)
	}
	held.Release()
	again, err := HoldLock(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	again.Release()
}

func TestAContenderReadsTheOwnerAfterTheReservedLockByte(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "owner.lock")
	held := tryLockAt(t, path)
	defer held.Release()
	if _, err := held.File().WriteString(" {\"pid\":42}\n"); err != nil {
		t.Fatal(err)
	}
	if contender := tryLockAt(t, path); contender != nil {
		t.Fatal("a second holder took the lock")
	}
	reader, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if _, err := reader.Seek(1, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	if owner, err := io.ReadAll(reader); err != nil || string(owner) != "{\"pid\":42}\n" {
		t.Errorf("the contender read %q, %v", owner, err)
	}
}

func TestAWriteReplacesTheFileWholeAndLeavesNothingBesideIt(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "state", "x.json")
	for _, data := range []string{"one", "two"} {
		if err := AtomicWrite(path, []byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "two" {
		t.Errorf("the file holds %q, %v", data, err)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if !slices.Equal(names, []string{"x.json"}) {
		t.Errorf("the directory holds %v", names)
	}
}

// tryLockAt is TryLock that fails the test on an error.
func tryLockAt(t *testing.T, path string) *FileLock {
	t.Helper()
	lock, err := TryLock(path)
	if err != nil {
		t.Fatal(err)
	}
	return lock
}
