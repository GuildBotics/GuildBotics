//go:build unix

package environment

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExecutableConflictsAndNonRegularFilesKeepTheirKind(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	c := newCopy(t, root, nil, filepath.Join(root, "lock"))
	var copied []string
	for _, name := range []string{"first", "second"} {
		writeFile(t, filepath.Join(root, name), "host")
		if err := os.Chmod(filepath.Join(root, name), 0o700); err != nil {
			t.Fatal(err)
		}
		copied = append(copied, string(copiedLine(t, name, sha256Hex([]byte("host")))))
	}
	assertFeedback(t, writeBackNow(c, strings.Join(copied, "\n"), `{"path":"first","content":"eA==","executable":true}
{"path":"second","content":"eA==","executable":true}`), c, "conflict", "first, second")
	if err := os.Mkdir(filepath.Join(root, "directory"), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "first"), filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"directory", "link"} {
		assertFeedback(t, writeBackNow(c, "", `{"path":"`+path+`","content":"eA=="}`), c, "refused", "")
	}
}

func TestADirectorySwappedForALinkAfterChecksIsNeverFollowed(t *testing.T) {
	t.Parallel()
	root, outside := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "parent"), 0o777); err != nil {
		t.Fatal(err)
	}
	c := newCopy(t, root, nil, filepath.Join(root, "lock"))
	err := commitNow(c, "", `{"path":"parent/file","content":"eA=="}`, writeBackHooks{beforeStage: func() {
		if err := os.Rename(filepath.Join(root, "parent"), filepath.Join(root, "moved")); err != nil {
			t.Error(err)
		}
		if err := os.Symlink(outside, filepath.Join(root, "parent")); err != nil {
			t.Error(err)
		}
	}})
	if err == nil || present(filepath.Join(outside, "file")) {
		t.Errorf("the write-back answered %v, through the link", err)
	}
}

func TestALinkOnThePathIsRefused(t *testing.T) {
	t.Parallel()
	temp := t.TempDir()
	root := filepath.Join(temp, "root")
	if err := os.Mkdir(root, 0o777); err != nil {
		t.Fatal(err)
	}
	c := newCopy(t, root, nil, filepath.Join(temp, "lock"))
	if err := os.Symlink(temp, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if writeBackNow(c, "", `{"path":"link/out","content":"eA=="}`) == nil || present(filepath.Join(temp, "out")) {
		t.Error("a change was written through a link")
	}
}

func TestColonNamesAreWritableOnUnix(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	c := newCopy(t, root, nil, filepath.Join(root, "lock"))
	writeFile(t, filepath.Join(root, "a:b"), "old")
	if err := writeBackNow(c, string(copiedLine(t, "a:b", sha256Hex([]byte("old")))), `{"path":"a:b","content":"bmV3"}`); err != nil ||
		readFile(t, filepath.Join(root, "a:b")) != "new" {
		t.Errorf("a:b answered %v", err)
	}
}

func TestGitMetadataBehindALinkIsNotSent(t *testing.T) {
	t.Parallel()
	temp := t.TempDir()
	path, outside := filepath.Join(temp, "repo"), filepath.Join(temp, "outside")
	if err := os.Mkdir(path, 0o777); err != nil {
		t.Fatal(err)
	}
	writeFile(t, outside, "outside\n")
	fixtureGit(t, path, "", "init", "-q")
	exclude := filepath.Join(path, ".git/info/exclude")
	_ = os.Remove(exclude)
	if err := os.MkdirAll(filepath.Dir(exclude), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, exclude); err != nil {
		t.Fatal(err)
	}
	_, err := CaptureWorktreeUpload(clientGit(t), t.TempDir(), newCopy(t, path, nil, filepath.Join(temp, "lock")))
	if refused, ok := errors.AsType[*WorktreeCaptureError](err); !ok || refused.Reason != "unsafe Git metadata file" {
		t.Errorf("a linked exclude file answered %v", err)
	}
}

func TestModesArePreservedAndHostModeChangesConflict(t *testing.T) {
	t.Parallel()
	temp := t.TempDir()
	root := filepath.Join(temp, "root")
	if err := os.Mkdir(root, 0o777); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(root, "script")
	writeFile(t, script, "old")
	if err := os.Chmod(script, 0o640); err != nil {
		t.Fatal(err)
	}
	c := newCopy(t, root, nil, filepath.Join(temp, "lock"))
	if err := writeBackNow(c, string(copiedLine(t, "script", sha256Hex([]byte("old")))),
		`{"path":"script","content":"bmV3","executable":true}`); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(script); err != nil || info.Mode().Perm() != 0o750 {
		t.Fatalf("the script is %v, %v", info.Mode(), err)
	}
	// The copied record says not executable: the host's mode changed.
	if writeBackNow(c, string(copiedLine(t, "script", sha256Hex([]byte("new")))),
		`{"path":"script","content":"eA==","executable":false}`) == nil || readFile(t, script) != "new" {
		t.Error("a host mode change was written over")
	}
	if err := os.Rename(root, filepath.Join(temp, "moved")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(root, 0o777); err != nil {
		t.Fatal(err)
	}
	if writeBackNow(c, "", `{"path":"new","content":"eA=="}`) == nil || present(filepath.Join(root, "new")) {
		t.Error("a replaced root was written to")
	}
}
