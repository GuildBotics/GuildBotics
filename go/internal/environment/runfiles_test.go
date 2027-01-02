package environment

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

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
