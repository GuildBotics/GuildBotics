package environment

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/basetest"
)

// expire makes the lease of the run whose files are at work past its retention.
func expire(t *testing.T, work string) {
	t.Helper()
	old := time.Now().Add(-RunFilesRetention - time.Second)
	if err := os.Chtimes(filepath.Join(filepath.Dir(work), "lease"), old, old); err != nil {
		t.Fatal(err)
	}
}

func TestRetriesReuseFilesOnlyAfterWritersAndReadersRelease(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	id := strings.Repeat("d", 32)
	first, err := PrepareRunFiles(root, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(first.Path, "partial.txt"), []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := PrepareRunFiles(root, id); err == nil {
		t.Fatal("a run's files were held twice")
	}
	first.Release()
	// Simulate an interruption between moving the old tree and installing its replacement.
	if err := os.Rename(first.Path, first.Path+".previous"); err != nil {
		t.Fatal(err)
	}
	retry, err := PrepareRunFiles(root, id)
	if err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(filepath.Join(retry.Path, "partial.txt")); string(data) != "partial" {
		t.Errorf("%q", data)
	}
	if _, err := CompletedRunFiles(root, id); err == nil {
		t.Fatal("a held run's files were read")
	}
	retry.Release()
	reader, err := CompletedRunFiles(root, id)
	if err != nil {
		t.Fatal(err)
	}
	other, err := CompletedRunFiles(root, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := PrepareRunFiles(root, id); err == nil {
		t.Fatal("a read run's files were held for writing")
	}
	path, _ := RunFilesDir(root, id)
	expire(t, path)
	for _, release := range []func(){func() {}, reader.Close} {
		release()
		if err := PruneRunFiles(root); err != nil || !exists(path) {
			t.Fatalf("%v: pruned while read", err)
		}
	}
	other.Close()
	if err := PruneRunFiles(root); err != nil || exists(path) {
		t.Fatalf("%v: not pruned", err)
	}
	if runtime.GOOS != "windows" {
		lease, err := PrepareRunFiles(root, id)
		if err != nil {
			t.Fatal(err)
		}
		lease.Release()
		if err := os.Remove(lease.Path); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(root, lease.Path); err != nil {
			t.Fatal(err)
		}
		if _, err := PrepareRunFiles(root, id); err == nil {
			t.Error("a linked run directory was used")
		}
	}
}

func TestRunDirectoriesArePrivateUntilFinishedAndRejectLinks(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	a, b := strings.Repeat("a", 32), strings.Repeat("b", 32)
	firstLease, err := PrepareRunFiles(root, a)
	if err != nil {
		t.Fatal(err)
	}
	secondLease, err := PrepareRunFiles(root, b)
	if err != nil {
		t.Fatal(err)
	}
	defer secondLease.Release()
	first, second := firstLease.Path, secondLease.Path
	if first == second {
		t.Fatal("two runs share a directory")
	}
	if err := os.WriteFile(filepath.Join(first, "output.txt"), []byte("result"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := CompletedRunFiles(root, a); err == nil {
		t.Fatal("a running run's files were read")
	}
	if _, err := RunFilesDir(root, "../outside"); err == nil {
		t.Fatal("a run ID climbed out")
	}
	firstLease.Release()
	dir, err := CompletedRunFiles(root, a)
	if err != nil {
		t.Fatal(err)
	}
	file, err := dir.Regular("output.txt")
	if err != nil {
		t.Fatal(err)
	}
	if info, _ := file.Stat(); info.Size() != 6 {
		t.Errorf("%d bytes", info.Size())
	}
	file.Close()
	for _, refused := range []string{"../finished", "/etc/passwd", "./output.txt", ""} {
		if _, err := dir.Regular(refused); err == nil {
			t.Errorf("%q was opened", refused)
		}
	}
	if _, err := CompletedRunFiles(root, b); err == nil {
		t.Fatal("a running run's files were read")
	}
	if runtime.GOOS != "windows" {
		os.Symlink("output.txt", filepath.Join(first, "link"))
		os.Symlink(second, filepath.Join(first, "outside"))
		for _, refused := range []string{"link", "outside/output.txt"} {
			if _, err := dir.Regular(refused); err == nil {
				t.Errorf("%q was opened", refused)
			}
		}
	}
	expire(t, first)
	if _, err := CompletedRunFiles(root, a); err == nil {
		t.Fatal("an expired run's files were read")
	}
	dir.Close()
	if err := PruneRunFiles(root); err != nil {
		t.Fatal(err)
	}
	if exists(first) || !exists(second) {
		t.Errorf("first kept %v, second kept %v", exists(first), exists(second))
	}
}

func TestCancellationAndPreRunFailuresReleaseTheLease(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for n := range 2 {
		id := strings.Repeat("0", 31) + string(rune('0'+n))
		lease, err := PrepareRunFiles(root, id)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(lease.Path, "partial.txt"), []byte("partial"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := base.Touch(lease.lock.File(), time.Now().Add(-RunFilesRetention-time.Second)); err != nil {
			t.Fatal(err)
		}
		if err := PruneRunFiles(root); err != nil || !exists(lease.Path) {
			t.Fatalf("%v: a held run was pruned", err)
		}
		lease.Release()
		complete, err := CompletedRunFiles(root, id)
		if err != nil {
			t.Fatal(err)
		}
		if file, err := complete.Regular("partial.txt"); err != nil {
			t.Error(err)
		} else {
			file.Close()
		}
		complete.Close()
	}
}

func init() {
	testRoles["crashing run"] = func() int {
		lease, err := PrepareRunFiles(os.Args[1], strings.Repeat("c", 32))
		if err != nil {
			return 1
		}
		if os.WriteFile(filepath.Join(lease.Path, "partial.txt"), []byte("partial"), 0o600) != nil {
			return 1
		}
		os.Exit(0)
		return 0
	}
}

func TestACrashedProcessReleasesTheLeaseAndOrphansExpire(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if output, err := basetest.Command(t, "crashing run", basetest.NewEnv(t), root).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	id := strings.Repeat("c", 32)
	complete, err := CompletedRunFiles(root, id)
	if err != nil {
		t.Fatal(err)
	}
	if file, err := complete.Regular("partial.txt"); err != nil {
		t.Error(err)
	} else {
		file.Close()
	}
	complete.Close()
	path, _ := RunFilesDir(root, id)
	expire(t, path)
	if err := PruneRunFiles(root); err != nil || exists(path) {
		t.Errorf("%v: the orphan was kept", err)
	}
}
