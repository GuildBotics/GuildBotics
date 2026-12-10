//go:build unix

package base

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

func TestSelectionDoesNotStartTheRepositorysFSMonitor(t *testing.T) {
	t.Parallel()
	temp := t.TempDir()
	root := filepath.Join(temp, "repo")
	writeTestFiles(t, root, "tracked", "t")
	fixtureGit(t, root, "init", "-q")
	fixtureGit(t, root, "add", "--", "tracked")
	probe := filepath.Join(temp, "fsmonitor")
	// A child writes the script Git runs: a file this process wrote could
	// still be open in a child it is starting (ETXTBSY).
	write := exec.Command("/bin/sh", "-c", `printf '#!/bin/sh\ntouch fsmonitor-ran\nprintf "token\\0"\n' >"$1" && chmod 755 "$1"`, "sh", probe)
	if out, err := write.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	fixtureGit(t, root, "config", "core.fsmonitor", probe)
	fixtureGit(t, root, "ls-files", "--others", "--ignored", "--exclude-standard", "--directory")
	if err := os.Remove(filepath.Join(root, "fsmonitor-ran")); err != nil {
		t.Fatalf("the fixture's monitor did not run: %v", err)
	}
	if got := listed(t, worktreeGit(t), root).Files; !slices.Equal(got, []string{"tracked"}) {
		t.Errorf("listed %q", got)
	}
	if exists(filepath.Join(root, "fsmonitor-ran")) {
		t.Error("the selection started the repository's monitor")
	}
}

func TestOnlySelectedNonUTF8NamesAreErrors(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	fixtureGit(t, root, "init", "-q")
	writeTestFiles(t, root, ".gitignore", "*.tmp\n", "tracked", "t")
	fixtureGit(t, root, "add", "--", "tracked")
	if err := os.WriteFile(filepath.Join(root, "file\xff.tmp"), []byte("i"), 0o644); errors.Is(err, syscall.EILSEQ) {
		t.Skip("this file system refuses names that are not UTF-8")
	} else if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "dir\xff.tmp"), 0o777); err != nil {
		t.Fatal(err)
	}
	writeTestFiles(t, root, "dir\xff.tmp/child", "i", ".guildbotics/file\xff", "i")
	if err := os.Symlink("missing", filepath.Join(root, "link\xff")); err != nil {
		t.Fatal(err)
	}
	git := worktreeGit(t)
	if got := listed(t, git, root).Files; !slices.Equal(got, []string{".gitignore", "tracked"}) {
		t.Fatalf("listed %q", got)
	}
	writeTestFile(t, filepath.Join(root, "selected\xff"), "s")
	if _, err := ListWorktree(git, root, nil); err == nil || !strings.Contains(err.Error(), "Non-UTF-8") {
		t.Errorf("a selected name that is not UTF-8 listed with %v", err)
	}
}
