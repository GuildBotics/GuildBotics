package config_test

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
)

func repoIn(t *testing.T, root string) *config.Repository {
	t.Helper()
	writes := base.NewSharedWrites(filepath.Join(root, "identity"), filepath.Join(root, "workspace"))
	writes.Timeout = 20 * time.Millisecond
	repo, err := config.NewRepository(writes)
	if err != nil {
		t.Fatal(err)
	}
	return repo
}

func applyText(name, text string) func(config.View, *base.Writer) error {
	return func(v config.View, w *base.Writer) error {
		path, err := v.Path(name)
		if err != nil {
			return err
		}
		return w.WriteText(path, text)
	}
}

func reportRepo(paths ...string) func(config.View) (config.Revisions, error) {
	return func(v config.View) (config.Revisions, error) { return v.Revisions(paths...) }
}

func reportRepoTree(dir string) func(config.View) (config.Revisions, error) {
	return func(v config.View) (config.Revisions, error) { return v.TreeRevisions(dir) }
}

func refuseApply(t *testing.T) func(config.View, *base.Writer) error {
	return func(config.View, *base.Writer) error {
		t.Error("a refused write must not apply")
		return nil
	}
}

func TestGitBlobIDsAndOneCallCompareApplyReport(t *testing.T) {
	t.Parallel()
	if got := config.BlobID(nil); got != "e69de29bb2d1d6434b8b29ae775ad8c2e48c5391" {
		t.Errorf("empty blob: %s", got)
	}
	if got := config.BlobID([]byte("hello\n")); got != "ce013625030ba8dba906f756967f9e9ca394464a" {
		t.Errorf("hello blob: %s", got)
	}
	repo := repoIn(t, t.TempDir())
	old, err := repo.Revisions("team/a.yml")
	if err != nil || old["team/a.yml"] != "" {
		t.Fatalf("absent revision: %v %v", old, err)
	}
	applied := 0
	receipt, err := repo.Write(old, nil, func(v config.View, w *base.Writer) error {
		applied = 42
		return applyText("team/a.yml", "name: 名\n")(v, w)
	}, reportRepo("team/a.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if applied != 42 || receipt["team/a.yml"] != config.BlobID([]byte("name: 名\n")) {
		t.Fatalf("receipt %v, applied %d", receipt, applied)
	}
	snapshot, err := repo.ReadConfig("team/a.yml")
	if err != nil || snapshot.Content != "name: 名\n" || snapshot.RelativePath != "config/team/a.yml" {
		t.Fatalf("snapshot %+v, %v", snapshot, err)
	}
	_, err = repo.Write(old, nil, refuseApply(t), func(config.View) (config.Revisions, error) {
		t.Error("a refused write must not report")
		return nil, nil
	})
	var stale *config.StaleConfigWriteError
	if !errors.As(err, &stale) {
		t.Fatalf("stale write: %v", err)
	}
	if stale.RelativePath != "config/team/a.yml" || !maps.Equal(stale.Revisions, receipt) {
		t.Errorf("stale %+v, want the receipt %v", stale, receipt)
	}
}

func TestDirectoryMembershipAndContentsAreIndependentRevisions(t *testing.T) {
	t.Parallel()
	repo := repoIn(t, t.TempDir())
	absent, err := repo.TreeRevisions("commands")
	if err != nil || absent["commands/"] != config.BlobID(nil) {
		t.Fatalf("absent directory: %v %v", absent, err)
	}
	first, err := repo.Write(absent, nil, applyText("commands/nested/a.md", "a"), reportRepoTree("commands"))
	if err != nil || first["commands/"] != config.BlobID([]byte("commands/nested/a.md\n")) {
		t.Fatalf("first: %v %v", first, err)
	}
	second, err := repo.Write(first, nil, applyText("commands/nested/a.md", "b"), reportRepoTree("commands"))
	if err != nil {
		t.Fatal(err)
	}
	if first["commands/"] != second["commands/"] || first["commands/nested/a.md"] == second["commands/nested/a.md"] {
		t.Errorf("membership and content revisions: %v then %v", first, second)
	}
	if _, err := repo.Write(config.Revisions{}, nil, applyText("commands/new.md", "new"), reportRepoTree("commands")); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Write(second, nil, refuseApply(t), reportRepoTree("commands")); err == nil {
		t.Error("a write from before a new file must not prune it")
	}
}

func TestReceiptIsObservedWhileBothLocksAreHeldAndBusyIsNotIO(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	repo := repoIn(t, root)
	_, err := repo.Write(config.Revisions{}, nil, func(config.View, *base.Writer) error { return nil },
		func(v config.View) (config.Revisions, error) {
			_, err := repoIn(t, root).Write(config.Revisions{}, nil, refuseApply(t),
				func(config.View) (config.Revisions, error) { return config.Revisions{}, nil })
			var busy *base.SharedWriteBusyError
			var pathError *fs.PathError
			if !errors.As(err, &busy) || errors.As(err, &pathError) {
				t.Errorf("a held lock is busy, not I/O: %v", err)
			}
			return v.Revisions("a")
		})
	if err != nil {
		t.Fatal(err)
	}
	lock, err := base.AcquireIdentityLock(filepath.Join(root, "identity"), 0)
	if err != nil {
		t.Fatalf("the locks are released after the write: %v", err)
	}
	lock.Release()
}

func TestPathsCannotEscapeConfigAndIOErrorsAreNotContention(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	repo := repoIn(t, root)
	for _, name := range []string{"", " ", "../a", "/a", "C:/a", `\\server\a`} {
		if _, err := repo.ReadConfig(name); err == nil {
			t.Errorf("%q was read", name)
		}
	}
	dir := filepath.Join(root, "workspace", ".guildbotics", "config")
	if err := os.MkdirAll(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		return // a link needs privileges, and a path under a file is absent there
	}
	if err := os.Symlink(root, filepath.Join(dir, "outside")); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ReadConfig("outside/absent"); err == nil {
		t.Error("a link out of config/ was read")
	}
	if _, err := repo.TreeRevisions("outside"); err == nil {
		t.Error("a link out of config/ was listed")
	}
	if err := os.WriteFile(filepath.Join(dir, "file"), []byte("not a directory"), 0o666); err != nil {
		t.Fatal(err)
	}
	_, err := repo.ReadConfig("file/child")
	var pathError *fs.PathError
	var busy *base.SharedWriteBusyError
	if !errors.As(err, &pathError) || errors.As(err, &busy) {
		t.Errorf("reading under a file is an I/O error: %v", err)
	}
}

func TestOnlyTheRevisionsSentAreComparedEachInItsOwnRoot(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	repo := repoIn(t, root)
	write := func(expected config.Revisions) (config.Revisions, error) {
		return repo.Write(expected, []string{"team/members/a/identity.yml"},
			applyText("team/b.yml", "b\n"), reportRepo("team/b.yml"))
	}
	// Nothing sent compares nothing, whatever exists.
	for range 2 {
		if _, err := write(config.Revisions{}); err != nil {
			t.Fatal(err)
		}
	}
	identity := filepath.Join(root, "identity", ".guildbotics", "config", "team", "members", "a", "identity.yml")
	if err := os.MkdirAll(filepath.Dir(identity), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(identity, []byte("person_id: a\n"), 0o666); err != nil {
		t.Fatal(err)
	}
	// An identity path is compared in the identity root, and a refusal names
	// it under config/ as every other one, with that root's revisions.
	_, err := write(config.Revisions{"team/members/a/identity.yml": ""})
	var stale *config.StaleConfigWriteError
	if !errors.As(err, &stale) {
		t.Fatalf("stale identity: %v", err)
	}
	want := config.Revisions{"team/members/a/identity.yml": config.BlobID([]byte("person_id: a\n"))}
	if stale.RelativePath != "config/team/members/a/identity.yml" || !maps.Equal(stale.Revisions, want) {
		t.Errorf("stale %+v", stale)
	}
	if _, err := write(stale.Revisions); err != nil {
		t.Fatal(err)
	}
	for _, outside := range []string{"../state/workspace.json", "/etc/passwd", ""} {
		_, err := write(config.Revisions{outside: "abc"})
		var invalid *config.InvalidRevisionPathError
		if !errors.As(err, &invalid) {
			t.Errorf("%q: %v", outside, err)
		}
	}
}
