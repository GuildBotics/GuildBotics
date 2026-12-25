//go:build unix

package api_test

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"guildbotics/go/internal/server/servertest"
)

// pipeAt puts a FIFO at path. A read waiting for its writer fails the test,
// and is ended rather than left to hang it.
func pipeAt(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			case <-time.After(2 * time.Second):
			}
			// Opens only while a reader has the FIFO open.
			if w, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
				_ = w.Close()
				t.Errorf("%s was waited for", path)
			}
		}
	}()
	t.Cleanup(func() {
		close(stop)
		<-stopped
	})
}

// A setting that is no regular file cannot be read. Nothing waits for it, and
// it is not taken for a missing one.
func TestAnOpenedWorkspacesSettingsAreOnlyReadFromFiles(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"project", "participation", "identity", "transcripts", "debug"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newSetupFixture(t, servertest.Options{})
			opened := filepath.Join(f.Root, "opened")
			settings := filepath.Join(opened, ".guildbotics", "config")
			local := filepath.Join(opened, ".guildbotics", "local")
			files := map[string]string{
				"project":       filepath.Join(settings, "team", "project.yml"),
				"participation": filepath.Join(settings, "team", "members", "alice", "member.yml"),
				"identity":      filepath.Join(f.identity(), "team", "members", "alice", "identity.yml"),
				"transcripts":   filepath.Join(settings, "transcripts.yml"),
				"debug":         filepath.Join(local, "debug.env"),
			}
			replaceFixtureFile(t, files["project"], "language: ja\n")
			replaceFixtureFile(t, files["participation"], "is_active: true\n")
			replaceFixtureFile(t, files["identity"], "person_id: alice\nname: Alice\nperson_type: agent\n")
			old := filepath.Join(local, "run", "sessions", "old.jsonl")
			replaceFixtureFile(t, old, "{}\n")
			changed := time.Now().AddDate(0, 0, -60)
			if err := os.Chtimes(old, changed, changed); err != nil {
				t.Fatal(err)
			}
			pipeAt(t, files[name])

			f.request(t, "POST", "/workspace", map[string]any{"workspace_dir": opened}, 200)
			switch name {
			case "project":
				f.request(t, "GET", "/team", nil, 500)
			case "participation", "identity":
				answer := f.result(t, "POST", "/verify", nil, 200)
				if row := diagnosticRow(t, answer["checks"], "code", "team_load"); row["status"] != "error" {
					t.Errorf("the team: %v", row)
				}
			case "transcripts":
				if _, err := os.Stat(old); err != nil {
					t.Errorf("the transcript: %v", err)
				}
				f.request(t, "GET", "/transcripts/settings", nil, 500)
			case "debug":
				if debug := f.result(t, "GET", "/runtime/debug", nil, 200); debug["log_level"] != "INFO" {
					t.Errorf("the flags are %v", debug)
				}
			}
		})
	}
}
