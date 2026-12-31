package base

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAFileIsReplacedOnceItsReaderIsDone(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "file")
	writeTestFile(t, path, "old")
	reader, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(20*time.Millisecond, func() { _ = reader.Close() })
	if err := AtomicWrite(path, []byte("new")); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "new" {
		t.Fatalf("%q %v", data, err)
	}
}
