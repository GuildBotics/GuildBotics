package branvil

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"guildbotics/go/internal/branvil/store"
)

func TestBackupKeepsFilesUntilItsSnapshotCopiesThem(t *testing.T) {
	t.Parallel()
	data := filepath.Join(t.TempDir(), "data")
	layout := Layout(data)
	if err := layout.Create(); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(layout.DB(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	git := filepath.Join(data, "fixture-git")
	script := `#!/bin/sh
: > snapshot-ready
while [ ! -f snapshot-release ]; do sleep 0.02; done
printf 'git version fixture\n'
`
	if err := os.WriteFile(git, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := &Config{DataDir: data, ConfigFile: defaultConfigFile(), File: layout.ConfigFile()}
	a := NewApp(cfg, "http://127.0.0.1:7878", s, &MemoryVault{}, git)
	expired := filepath.Join(layout.Attachments(), "atc_expired")
	if err := os.WriteFile(expired, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * attachmentGrace)
	if err := os.Chtimes(expired, old, old); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(filepath.Dir(data), "backup")
	done := make(chan error, 1)
	go func() {
		_, err := a.backup(t.Context(), &caller{member: &Member{Kind: MemberOwner}}, backupInput{To: dest})
		done <- err
	}()
	defer func() {
		if err := os.WriteFile(filepath.Join(data, "snapshot-release"), nil, 0o600); err != nil {
			t.Error(err)
		}
		if err := <-done; err != nil {
			t.Error(err)
		}
		if data, err := os.ReadFile(filepath.Join(dest, "attachments", "atc_expired")); err != nil || string(data) != "fixture" {
			t.Errorf("backup attachment: %q, %v", data, err)
		}
		if n, err := a.sweepAttachments(); err != nil || n != 1 {
			t.Errorf("sweep after backup removed %d: %v", n, err)
		}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(data, "snapshot-ready")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("backup did not reach the snapshot")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if n, err := a.sweepAttachments(); err != nil || n != 0 {
		t.Errorf("sweep during backup removed %d: %v", n, err)
	}
}

func TestBackupRequestOnlyNamesTheCIOmissionWhenSelected(t *testing.T) {
	for _, c := range []struct {
		without bool
		want    string
	}{
		{false, `{"to":"/backup"}`},
		{true, `{"to":"/backup","without_ci_files":true}`},
	} {
		got, err := json.Marshal(backupInput{To: "/backup", WithoutCIFiles: c.without})
		if err != nil || string(got) != c.want {
			t.Errorf("request: %s, %v", got, err)
		}
	}
}

func TestLandingSweepReadsTheCurrentArchiveState(t *testing.T) {
	s, err := store.Open(Layout(t.TempDir()).DB(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	repo := Repo{ID: "repo_fixture", Path: "acme/demo", Archived: true}
	if err := s.Write(func(w *store.Writer) error { return w.Put(store.Repos, idKey(repo.ID), repo) }); err != nil {
		t.Fatal(err)
	}
	a := NewApp(&Config{}, "http://127.0.0.1:7878", s, nil, "git")
	// The pull can disappear from the sweep's candidates while it waits to
	// take the repository lock. The current archived record ends the sweep
	// before any pull or Git lookup.
	notify := true
	if err := a.sweepPullLanding(t.Context(), repo.ID, 1, &notify); err != nil {
		t.Fatal(err)
	}
}

func TestBackupRejectsReplacedDestination(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	data := filepath.Join(root, "data")
	layout := Layout(data)
	if err := layout.Create(); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(layout.DB(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(layout.path(languageFile), []byte("ja"), 0600); err != nil {
		t.Fatal(err)
	}
	// Git runs in the data directory after the database snapshot.
	git := filepath.Join(data, "fixture-git")
	script := `#!/bin/sh
set -e
mv ../backup ../original
mkdir ../backup
echo keep > ../backup/backup.partial
printf 'git version fixture\n'
`
	if err := os.WriteFile(git, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(root, "backup")
	if err := BackupOffline(t.Context(), data, dest, "http://127.0.0.1:7878", git); err == nil {
		t.Error("backup succeeded after its destination changed")
	}
	if b, err := os.ReadFile(filepath.Join(dest, "backup.partial")); err != nil || string(b) != "keep\n" {
		t.Errorf("replacement marker changed: %q, %v", b, err)
	}
	for _, path := range []string{"backup/manifest.json", "backup/owner-language", "original/backup.partial", "original/manifest.json"} {
		if _, err := os.Stat(filepath.Join(root, path)); !os.IsNotExist(err) {
			t.Errorf("unexpected %s: %v", path, err)
		}
	}
}
