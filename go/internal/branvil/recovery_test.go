package branvil_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/branvil/store"
)

func TestMain(m *testing.M) {
	basetest.Main(m, map[string]func() int{
		"branvil-crash": serveCrashFixture,
		"image-sync":    syncImagesFixture,
		"blocked-hook": func() int {
			f, err := os.Create("refs/heads/interrupted.lock")
			if err != nil {
				panic(err)
			}
			defer f.Close()
			time.Sleep(time.Minute)
			return 1
		},
	})
}

func serveCrashFixture() int {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	baseURL := "http://" + ln.Addr().String()
	cfg, err := branvil.LoadConfig("", os.Args[1])
	if err != nil {
		panic(err)
	}
	cfg.Failpoint = os.Getenv("GUILDBOTICS_FAILPOINT")
	svc, err := branvil.Open(context.Background(), cfg, &branvil.MemoryVault{}, baseURL, os.Args[2])
	if err != nil {
		panic(err)
	}
	svc.SetHost(branviltest.Host{})
	fmt.Println(baseURL)
	if err := http.Serve(ln, svc.HandlerWith(svc.TestRoutes())); err != nil {
		panic(err)
	}
	return 0
}

func startCrashFixture(t *testing.T, w *branviltest.World, failpoint string) (string, func(), *os.Process) {
	t.Helper()
	env := basetest.NewEnv(t).With("GUILDBOTICS_FAILPOINT", failpoint)
	cmd := basetest.Command(t, "branvil-crash", env, w.Data, branviltest.GitPath(t))
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(line), func() {
		t.Helper()
		if err := cmd.Wait(); err == nil {
			t.Fatal("failpoint did not stop the service")
		}
	}, cmd.Process
}

func captureServiceLog(t *testing.T) *bytes.Buffer {
	var log bytes.Buffer
	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	return &log
}

func TestStartupCompletesOrDropsTheJournaledMerge(t *testing.T) {
	for _, phase := range []string{"before", "after"} {
		t.Run(phase, func(t *testing.T) {
			w := branviltest.NewWorld(t, nil)
			ticket := w.Ticket("Recover")
			w.PushChange("feature", "f.txt", "one")
			w.OpenPull("feature", []any{map[string]any{"url": ticket.S("url"), "closes": true}})
			path := landPath(w, 1)
			pull := w.OK(path, w.Mira)
			w.Stop()
			url, wait, _ := startCrashFixture(t, w, "merge_"+phase+"_update_ref")
			payload, err := json.Marshal(mergeInputFor(pull))
			if err != nil {
				t.Fatal(err)
			}
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url+branvil.APIPrefix+path+"/merge", bytes.NewReader(payload))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+w.Owner)
			req.Header.Set("Content-Type", "application/json")
			if resp, err := http.DefaultClient.Do(req); err == nil {
				resp.Body.Close()
				t.Fatalf("merge returned an HTTP response despite the crash: %d", resp.StatusCode)
			}
			wait()
			bare := branvil.Layout(w.Data).RepoDir(branviltest.Repo)
			main, err := branviltest.Git(t, bare, "rev-parse", "refs/heads/main")
			if err != nil {
				t.Fatal(err)
			}
			want := pull.S("base_sha")
			if phase == "after" {
				want = pull.S("head_sha")
			}
			if main != want {
				t.Fatalf("Git main at %s, want %s", main, want)
			}
			log := captureServiceLog(t)
			w.Restart()
			if !strings.Contains(log.String(), map[string]string{"before": "discarded pending merge", "after": "completed pending merge"}[phase]) {
				t.Error(log.String())
			}
			after := w.OK(path, w.Mira)
			closed := w.OK(w.RepoPath()+"/tickets/1", w.Mira).S("state") == "closed"
			if after.B("merged") != (phase == "after") || closed != (phase == "after") {
				t.Fatalf("phase %s: pull %s, ticket closed=%v", phase, after.String(), closed)
			}
			if phase == "after" {
				checks := w.OK(path+"/checks", w.Mira).At("merge_checks")
				if checks.S("source") != "merge" || checks.S("required_checks") != "passed" ||
					checks.S("head_sha") != pull.S("head_sha") || checks.S("base_sha") != pull.S("base_sha") ||
					len(checks.Items("checks")) != 0 {
					t.Fatalf("recovered merge evidence: %s", checks.String())
				}
			}
			if n := w.OK("/admin/diagnostics", w.Owner).N("storage", "pending_ref_operations"); n != 0 {
				t.Fatalf("pending operations after restart: %v", n)
			}
		})
	}
}

func TestStartupRecordsPushWhenPostReceiveCrashes(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	w.PushChange("feature", "f.txt", "one")
	w.OpenPull("feature", []any{})
	path := landPath(w, 1)
	before := w.OK(path, w.Mira)
	push := w.FixtureToken("mira", "push")
	w.Stop()
	url, wait, _ := startCrashFixture(t, w, "post_receive_before_record")
	if err := os.WriteFile(filepath.Join(w.Work, "f.txt"), []byte("one\ntwo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.Git("commit", "-qam", "unrecorded")
	head := w.Git("rev-parse", "HEAD")
	_, _ = branviltest.GitHTTP(t, w.Work, "mira", push, "push", "-q", url+"/git/acme/demo.git", "HEAD:refs/heads/feature")
	wait()
	w.Restart()
	after := w.OK(path, w.Mira)
	if after.S("head_sha") != head || after.S("updated_at") <= before.S("updated_at") {
		t.Fatalf("updated pull after rescan: %s", after.String())
	}
}

func TestStartupRemovesStaleGitLocks(t *testing.T) {
	log := captureServiceLog(t)
	w := branviltest.NewWorld(t, nil)
	w.PushChange("feature", "f.txt", "one")
	w.OpenPull("feature", []any{})
	w.Stop()
	bare := branvil.Layout(w.Data).RepoDir(branviltest.Repo)
	for _, rel := range []string{"refs/heads/feature.lock", "config.lock", "objects/info/commit-graphs/commit-graph-chain.lock"} {
		path := filepath.Join(bare, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	w.Restart()
	if strings.Count(log.String(), "removed stale Git lock") != 3 {
		t.Error(log.String())
	}
	w.PushChange("feature", "f.txt", "two")
	path := landPath(w, 1)
	w.Want(200, "POST", path+"/merge", w.Owner, mergeInputFor(w.OK(path, w.Owner)))
}

func TestMaintenanceRefusesToOpenTheRunningService(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	for name, check := range map[string]func(string, io.Writer) error{"check": branvil.Check, "reindex": branvil.Reindex} {
		if err := check(w.Data, io.Discard); err == nil {
			t.Errorf("%s accepted a live database", name)
		}
	}
	runner := w.Member(w.Owner, "builder", "runner")
	w.Want(403, "GET", w.RepoPath(), runner, nil)
	w.Stop()
	if err := branvil.Reindex(w.Data, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := branvil.Check(w.Data, io.Discard); err != nil {
		t.Fatal(err)
	}
}

func TestRunningBackupRestoresGitAndLinkedRecords(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	ticket := w.Ticket("Back me up")
	image := pngOf(32)
	attachment := upload(t, w.Server, w.Mira, "fixture.png", "image/png", image)
	if attachment.status != 201 {
		t.Fatalf("attachment upload: %d", attachment.status)
	}
	imageURL := attachment.json().S("url")
	w.Want(200, "PATCH", w.RepoPath()+"/tickets/1", w.Mira, map[string]any{"body": "![fixture](" + imageURL + ")"})
	head := w.PushChange("ticket/1", "f.txt", "one")
	w.OpenPull("ticket/1", []any{map[string]any{"url": ticket.S("url"), "closes": true}})
	path := landPath(w, 1)
	w.Want(201, "POST", path+"/reviews", w.Rowan, map[string]any{"verdict": "approve", "commit": head})
	w.Want(201, "POST", path+"/comments", w.Mira, map[string]any{"body": "ready"})
	w.Want(200, "PUT", "/admin/language", w.Owner, map[string]any{"language": "ja", "initialize": true})
	late := w.Want(200, "PUT", "/admin/language", w.Owner, map[string]any{"language": "en", "initialize": true})
	if got := late.S("language"); got != "ja" {
		t.Fatalf("late initialization returned %q", got)
	}
	if got := w.OK("/admin/language", w.Owner).S("language"); got != "ja" {
		t.Fatalf("late initialization left %q", got)
	}
	w.Want(200, "PUT", "/admin/webhook", w.Owner, map[string]any{"url": "http://127.0.0.1:9001/fixture-credential"})
	w.Stop()
	branviltest.EditRecords(t, branvil.Layout(w.Data).DB(), store.Members, func(member map[string]any) {
		if member["name"] == "alice" {
			member["accounts"] = []any{map[string]any{"provider": "github", "login": "fixture", "kind": "token", "set_at": "2000-01-01T00:00:00Z"}}
		}
	})
	source := branvil.NewSecrets(w.Vault, w.Data)
	if err := w.Vault.Set(source.Account("alice", "github"), "fixture-account-credential"); err != nil {
		t.Fatal(err)
	}
	w.Restart()
	from := filepath.Join(w.Dir, "backup")
	if err := branvil.RequestBackup(t.Context(), w.URL, w.Owner, from, false, false); err != nil {
		t.Fatal(err)
	}
	w.Want(400, "POST", "/admin/backup", w.Owner, map[string]any{"to": filepath.Join(w.Data, "inside")})
	dest := filepath.Join(w.Dir, "restored")
	var out strings.Builder
	excluded, err := branvil.Restore(t.Context(), from, dest, branviltest.GitPath(t), &out)
	if err != nil {
		t.Fatalf("restore: %v, %s", err, out.String())
	}
	if !slices.Contains(excluded, branvil.BackupAccount{Member: "alice", Provider: "github"}) {
		t.Errorf("missing excluded credential: %v", excluded)
	}
	restored := branvil.NewSecrets(w.Vault, dest)
	if _, found, err := w.Vault.Get(restored.Account("alice", "github")); err != nil || found {
		t.Errorf("an upstream credential crossed the restore, found=%t error=%v", found, err)
	}
	s := branviltest.Start(t, dest, w.Vault)
	if got := s.OK("/admin/language", w.Owner).S("language"); got != "ja" {
		t.Fatalf("restored owner language: %q", got)
	}
	pull := s.OK(path, w.Mira)
	if pull.S("head_sha") != head || !pull.B("tickets", 0, "closes") || pull.N("approvals") != 1 {
		t.Fatalf("restored pull: %s", pull.String())
	}
	if got := s.OK(path+"/comments", w.Mira).S("items", 0, "body"); got != "ready" {
		t.Errorf("restored comment: %q", got)
	}
	if got := s.OK(w.RepoPath()+"/tickets/1", w.Mira).S("title"); got != "Back me up" {
		t.Errorf("restored ticket: %q", got)
	}
	if got := sendRaw(t, s, http.MethodGet, imageURL, w.Mira, nil, nil); got.status != 200 || !bytes.Equal(got.body, image) {
		t.Errorf("restored attachment: %d", got.status)
	}
	if s.OK("/admin/webhook", w.Owner).B("set") {
		t.Error("a vault credential crossed the restore")
	}
	manifest := filepath.Join(from, "manifest.json")
	blob, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	altered := bytes.Replace(blob, []byte(`"path": "branvil.db"`), []byte(`"path": "../branvil.db"`), 1)
	if bytes.Equal(blob, altered) {
		t.Fatal("database path missing from manifest")
	}
	if err := os.WriteFile(manifest, altered, 0o600); err != nil {
		t.Fatal(err)
	}
	invalid := filepath.Join(w.Dir, "invalid")
	if _, err := branvil.Restore(context.Background(), from, invalid, branviltest.GitPath(t), io.Discard); err == nil {
		t.Error("accepted an escaping manifest path")
	}
	if err := os.WriteFile(manifest, blob, 0o600); err != nil {
		t.Fatal(err)
	}
	snapshot, err := os.ReadFile(branvil.Layout(from).DB())
	if err != nil {
		t.Fatal(err)
	}
	snapshot[len(snapshot)-1] ^= 1
	if err := os.WriteFile(branvil.Layout(from).DB(), snapshot, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := branvil.Restore(t.Context(), from, invalid, branviltest.GitPath(t), io.Discard); err == nil {
		t.Error("accepted a corrupted file")
	}
	if _, err := os.Stat(invalid); !os.IsNotExist(err) {
		t.Errorf("failed restore created its destination: %v", err)
	}
}

// The service reads and writes through a link in its data directory. A backup
// neither leaves out what the link leads to nor copies files from outside.
func TestABackupRefusesLinksInItsSource(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	image := pngOf(32)
	attachment := upload(t, w.Server, w.Mira, "fixture.png", "image/png", image)
	if attachment.status != 201 {
		t.Fatalf("attachment upload: %d", attachment.status)
	}
	layout := branvil.Layout(w.Data)
	unrelated := filepath.Join(layout.CILogs(), "unrelated")
	for _, dir := range []string{layout.CILogs(), layout.CIArtifacts()} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(unrelated, []byte("unrelated"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, linked string
		written      bool // the link is found only while copying
	}{
		{"attachments", layout.Attachments(), false},
		{"ci", filepath.Dir(layout.CILogs()), false},
		{"logs", layout.CILogs(), false},
		{"artifacts", layout.CIArtifacts(), false},
		{"file", unrelated, true},
	} {
		moved := filepath.Join(w.Dir, "moved-"+c.name)
		if err := os.Rename(c.linked, moved); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(moved, c.linked); err != nil {
			t.Fatal(err)
		}
		if got := sendRaw(t, w.Server, http.MethodGet, attachment.json().S("url"), w.Mira, nil, nil); got.status != 200 || !bytes.Equal(got.body, image) {
			t.Fatalf("%s: attachment: %d", c.name, got.status)
		}
		to := filepath.Join(w.Dir, "backup-"+c.name)
		status, body := w.Post("/admin/backup", w.Owner, map[string]any{"to": to})
		branviltest.WantError(t, status, body, http.StatusBadRequest, "invalid", "linked "+c.name)
		if _, err := os.Stat(to); os.IsNotExist(err) == c.written {
			t.Errorf("%s: the refused backup's directory: %v", c.name, err)
		}
		for _, name := range []string{"manifest.json", "ci/logs/unrelated"} {
			if _, err := os.Stat(filepath.Join(to, name)); !os.IsNotExist(err) {
				t.Errorf("%s: the refused backup has %s: %v", c.name, name, err)
			}
		}
		if c.name == "ci" {
			w.Want(200, "POST", "/admin/backup", w.Owner, map[string]any{"to": to, "without_ci_files": true})
		}
		if err := os.Remove(c.linked); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(moved, c.linked); err != nil {
			t.Fatal(err)
		}
	}
	w.Want(200, "POST", "/admin/backup", w.Owner, map[string]any{"to": filepath.Join(w.Dir, "backup")})
}

// A macOS volume opens the data directory under another spelling, too.
func TestABackupRefusesTheDataDirectoryInAnotherSpelling(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	alias := filepath.Join(filepath.Dir(w.Data), strings.ToUpper(filepath.Base(w.Data)))
	if _, err := os.Stat(alias); runtime.GOOS == "linux" && os.IsNotExist(err) {
		t.Skip("the file system tells the spellings apart")
	}
	status, body := w.Post("/admin/backup", w.Owner, map[string]any{"to": filepath.Join(alias, "attachments", "backup")})
	branviltest.WantError(t, status, body, http.StatusBadRequest, "invalid", "a backup inside the data directory")
	if _, err := os.Stat(filepath.Join(w.Data, "attachments", "backup")); !os.IsNotExist(err) {
		t.Errorf("the refused backup touched the data directory: %v", err)
	}
}

func TestPullsTicketsAndTokensSurviveRestart(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	ticket := w.Ticket("Persist")
	head := w.PushChange("feature", "f.txt", "one")
	w.OpenPull("feature", []any{map[string]any{"url": ticket.S("url"), "closes": true}})
	path := landPath(w, 1)
	w.Want(201, "POST", path+"/comments", w.Rowan, map[string]any{"body": "kept"})
	w.Restart()
	if got := w.OK(w.RepoPath()+"/tickets/1", w.Mira).S("title"); got != "Persist" {
		t.Errorf("ticket: %s", got)
	}
	p := w.OK(path, w.Mira)
	if p.S("head_sha") != head || !p.B("tickets", 0, "closes") {
		t.Errorf("pull: %s", p.String())
	}
	if got := w.OK(path+"/comments", w.Rowan).S("items", 0, "body"); got != "kept" {
		t.Errorf("comment: %s", got)
	}
	if got := w.Ticket("Next").S("key"); got != "2" {
		t.Errorf("new ticket number: %s", got)
	}
}

func TestBackupRefusesAnIncompleteGitRefListing(t *testing.T) {
	w := branviltest.NewWorld(t, nil)
	broken := filepath.Join(branvil.Layout(w.Data).RepoDir(branviltest.Repo), "refs", "tags", "broken")
	if err := os.WriteFile(broken, []byte("broken\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := branvil.RequestBackup(t.Context(), w.URL, w.Owner, filepath.Join(w.Dir, "backup"), false, false); err == nil {
		t.Fatal("backup silently omitted an unreadable tag")
	}
}
