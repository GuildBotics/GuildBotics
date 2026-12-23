//go:build unix

package memberrun_test

import (
	"os"
	"path/filepath"
	"testing"

	"guildbotics/go/internal/protocol/memberrun"
)

func TestTransfersOnlyRegularFilesAndKeepsTheArchiveWithinItsDirectory(t *testing.T) {
	root := t.TempDir()
	source, target := filepath.Join(root, "source"), filepath.Join(root, "target")
	if err := os.MkdirAll(filepath.Join(source, "state"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "state/log"), []byte("session state"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("state/log", filepath.Join(source, "alias")); err != nil {
		t.Fatal(err)
	}
	returned, err := memberrun.Pack(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := memberrun.Unpack(returned, target, 100); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(target, "state/log")); err != nil || string(got) != "session state" {
		t.Fatalf("unpacked %q, %v", got, err)
	}
	if info, err := os.Stat(filepath.Join(target, "state/log")); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("unpacked mode %v, %v", info, err)
	}
	if _, err := os.Lstat(filepath.Join(target, "alias")); !os.IsNotExist(err) {
		t.Fatalf("the link was transferred: %v", err)
	}
	if err := memberrun.CopyStateFile(filepath.Join(source, "alias"), filepath.Join(target, "alias")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(target, "alias")); !os.IsNotExist(err) {
		t.Fatalf("the link was copied: %v", err)
	}
	if err := memberrun.Unpack(returned, filepath.Join(root, "small"), 12); err == nil {
		t.Fatal("an archive over its size budget was unpacked")
	}
}

func TestTransferPreservesUnixArtifactNames(t *testing.T) {
	for _, name := range []string{"mutation26:28.log", `a\b.log`} {
		t.Run(name, func(t *testing.T) {
			source, target := t.TempDir(), t.TempDir()
			if err := os.WriteFile(filepath.Join(source, name), []byte("log"), 0o600); err != nil {
				t.Fatal(err)
			}
			data, err := memberrun.Pack(source)
			if err != nil {
				t.Fatal(err)
			}
			if err := memberrun.Unpack(data, target, 3); err != nil {
				t.Fatal(err)
			}
			if got, err := os.ReadFile(filepath.Join(target, name)); err != nil || string(got) != "log" {
				t.Fatalf("read %q: %q, %v", name, got, err)
			}
		})
	}
}
