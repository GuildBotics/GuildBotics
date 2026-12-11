package environment

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/vm"
)

func newCopy(t *testing.T, host string, excluded []string, lock string) *WorktreeCopy {
	t.Helper()
	c, err := NewWorktreeCopy(host, "/work", excluded, lock)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// copiedLine is the guest's record of a copied file.
func copiedLine(t *testing.T, path, hash string) []byte {
	t.Helper()
	line, err := json.Marshal(map[string]any{"path": path, "sha256": hash, "executable": false})
	if err != nil {
		t.Fatal(err)
	}
	return line
}

func writeBackNow(c *WorktreeCopy, copied, changes string) error {
	return WriteBack(context.Background(), c, []byte(copied), []byte(changes))
}

func commitNow(c *WorktreeCopy, copied, changes string, hooks writeBackHooks) error {
	return transaction(c, []byte(copied), []byte(changes), &cancellation{}, hooks)
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func writeFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func present(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func entryCount(t *testing.T, dir string) int {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	return len(entries)
}

// assertFeedback checks that err is the write-back failure kind for c,
// naming paths, as a person reads it in English and Japanese.
func assertFeedback(t *testing.T, err error, c *WorktreeCopy, kind, paths string) {
	t.Helper()
	failure, ok := errors.AsType[*vm.Failure](err)
	if !ok || failure.Key != runtimeKeys+"worktree_"+kind {
		t.Fatalf("got %v, want the %s feedback", err, kind)
	}
	params := map[string]string{}
	for i := 0; i+1 < len(failure.Params); i += 2 {
		params[failure.Params[i]] = failure.Params[i+1]
	}
	root, reason := c.Host, params["reason"]
	if params["path"] != root || kind != "conflict" && reason == "" || kind != "refused" && params["paths"] != paths {
		t.Fatalf("the %s feedback has %v", kind, params)
	}
	want := map[string]map[string]string{
		"en": {
			"conflict": "The command's changes were not written back to " + root + ", because these files changed there while it ran: " + paths,
			"partial":  "Writing the command's changes back to " + root + " stopped partway (" + reason + "); these were written back: " + paths,
			"refused":  "The command's changes were not written back to " + root + ": " + reason,
		},
		"ja": {
			"conflict": "コマンドの実行中に次のファイルが " + root + " で変更されたため、コマンドの変更を書き戻しませんでした: " + paths,
			"partial":  "コマンドの変更を " + root + " に書き戻す途中で失敗しました（" + reason + "）。書き戻したファイル: " + paths,
			"refused":  "コマンドの変更を " + root + " に書き戻しませんでした: " + reason,
		},
	}
	for _, language := range []string{"en", "ja"} {
		if got := failure.Text(language); got != want[language][kind] {
			t.Errorf("%s: %q, want %q", language, got, want[language][kind])
		}
	}
}

// levelLogs records each message with its level.
type levelLogs struct {
	mu      sync.Mutex
	records []slog.Record
}

func (l *levelLogs) Enabled(context.Context, slog.Level) bool { return true }
func (l *levelLogs) Handle(_ context.Context, r slog.Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.records = append(l.records, r)
	return nil
}
func (l *levelLogs) WithAttrs([]slog.Attr) slog.Handler { return l }
func (l *levelLogs) WithGroup(string) slog.Handler      { return l }

func (l *levelLogs) all() []slog.Record {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]slog.Record(nil), l.records...)
}

func TestACancelledWriteBackStopsBeforeCommittingAndFinishesACommitItBegan(t *testing.T) {
	t.Parallel()
	// One phase at a time: each waits for every write-back to drain.
	for _, phase := range []string{"staged", "committing", "failing"} {
		t.Run(phase, func(t *testing.T) {
			root := t.TempDir()
			c := newCopy(t, root, nil, filepath.Join(root, "lock"))
			logs := &levelLogs{}
			c.Log = slog.New(logs)
			reached, release := make(chan struct{}), make(chan struct{})
			pause := func() {
				close(reached)
				select {
				case <-release:
				case <-time.After(5 * time.Second):
					t.Error("never released")
				}
			}
			hooks := writeBackHooks{
				beforeCommit: func() {
					if phase == "staged" {
						pause()
					}
				},
				beforePut: func(written int) {
					if phase != "staged" && written == 0 {
						pause()
					}
					if phase == "failing" && written == 1 {
						if err := os.Mkdir(filepath.Join(root, "blocked"), 0o777); err != nil {
							t.Error(err)
						}
					}
				},
			}
			ctx, cancel := context.WithCancel(context.Background())
			returned := make(chan error, 1)
			go func() {
				returned <- writeBack(ctx, c, nil, []byte(`{"path":"good","content":"eA=="}
{"path":"blocked","content":"eA=="}`), hooks)
			}()
			select {
			case <-reached:
			case <-time.After(2 * time.Second):
				t.Fatal("the write-back never reached its pause")
			}
			cancel()
			// The caller is free while the write-back is held.
			select {
			case err := <-returned:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("the cancelled caller got %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("the cancelled caller waited for the write-back")
			}
			soon, stop := context.WithTimeout(context.Background(), 5*time.Millisecond)
			if DrainWriteBacks(soon); soon.Err() == nil {
				t.Error("the drain ended while a write-back still ran")
			}
			stop()
			close(release)
			drained, stop := context.WithTimeout(context.Background(), 2*time.Second)
			if DrainWriteBacks(drained); drained.Err() != nil {
				t.Fatal("the drain did not end once the write-back did")
			}
			stop()
			held, err := base.TryLock(c.Lock)
			if held == nil || err != nil {
				t.Fatalf("the lock is still held: %v", err)
			}
			held.Release()
			entries, _ := os.ReadDir(root)
			for _, entry := range entries {
				if strings.HasPrefix(entry.Name(), ".guildbotics-") {
					t.Errorf("%s was left behind", entry.Name())
				}
			}
			records := logs.all()
			if phase == "staged" {
				if present(filepath.Join(root, "good")) || present(filepath.Join(root, "blocked")) || len(records) > 0 {
					t.Fatalf("a write-back cancelled before committing wrote, or logged %v", records)
				}
				return
			}
			if readFile(t, filepath.Join(root, "good")) != "x" || len(records) != 1 {
				t.Fatalf("logged %v", records)
			}
			level, message := records[0].Level, records[0].Message
			if phase == "failing" {
				_, after, _ := strings.Cut(message, "stopped partway (")
				reason, _, _ := strings.Cut(after, ");")
				if level != slog.LevelError || !strings.Contains(message, "write-back failed") ||
					strings.Contains(message, "worktree_partial") || reason == "" ||
					!strings.Contains(message, "these were written back: good") {
					t.Fatalf("logged %v %q", level, message)
				}
				return
			}
			if level != slog.LevelWarn || !strings.Contains(message, "were written back") ||
				!strings.Contains(message, root) || readFile(t, filepath.Join(root, "blocked")) != "x" {
				t.Fatalf("logged %v %q", level, message)
			}
		})
	}
}

func TestConflictsNameEveryChangedCreatedAndDeletedPathBeforeWriting(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	c := newCopy(t, root, nil, filepath.Join(root, "lock"))
	for _, name := range []string{"changed", "created", "deleted"} {
		writeFile(t, filepath.Join(root, name), "host")
	}
	var copied []string
	for _, path := range []string{"changed", "deleted", "missing"} {
		copied = append(copied, string(copiedLine(t, path, "old hash")))
	}
	err := writeBackNow(c, strings.Join(copied, "\n"), `{"path":"good","content":"eA=="}
{"path":"changed","content":"eA=="}
{"path":"created","content":"eA=="}
{"path":"deleted","deleted":true}
{"path":"missing","content":"eA=="}`)
	assertFeedback(t, err, c, "conflict", "changed, created, deleted, missing")
	if present(filepath.Join(root, "good")) {
		t.Error("a good change was written beside conflicts")
	}
	for _, name := range []string{"changed", "created", "deleted"} {
		if readFile(t, filepath.Join(root, name)) != "host" {
			t.Errorf("%s was changed", name)
		}
	}
}

func TestPayloadsUnsafePathsReplacedRootsAndLockErrorsAreRefused(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	c := newCopy(t, root, nil, filepath.Join(root, "lock"))
	for _, payload := range [][2]string{
		{"", "invalid"},
		{"invalid", ""},
		{"", `{"path":"../escape","content":"eA=="}`},
		{"", `{"path":"a","content":"invalid base64"}`},
	} {
		assertFeedback(t, writeBackNow(c, payload[0], payload[1]), c, "refused", "")
	}
	writeFile(t, filepath.Join(root, "not-directory"), "x")
	unlockable := *c
	unlockable.Lock = filepath.Join(root, "not-directory/lock")
	assertFeedback(t, writeBackNow(&unlockable, "", ""), c, "refused", "")

	outer := t.TempDir()
	host := filepath.Join(outer, "root")
	if err := os.Mkdir(host, 0o777); err != nil {
		t.Fatal(err)
	}
	replaced := newCopy(t, host, nil, filepath.Join(outer, "lock"))
	if err := os.Rename(host, filepath.Join(outer, "moved")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(host, 0o777); err != nil {
		t.Fatal(err)
	}
	assertFeedback(t, writeBackNow(replaced, "", ""), replaced, "refused", "")
}

func TestAWaitingLockErrorIsARefusal(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	c := newCopy(t, root, nil, filepath.Join(root, "not-directory/lock"))
	writeFile(t, filepath.Join(root, "not-directory"), "x")
	assertFeedback(t, WriteBack(t.Context(), c, nil, nil), c, "refused", "")
}

func TestPayloadLimitsIncludeTheExactBoundary(t *testing.T) {
	t.Parallel()
	if checkWorktreeSizes(64<<20, 1<<30) != nil || checkWorktreeSizes(64<<20+1, 0) == nil ||
		checkWorktreeSizes(0, 1<<30+1) == nil {
		t.Error("the limits are not 64 MiB of records and 1 GiB of changes")
	}
}

func TestAStagingFailureRemovesTemporaryFilesAndCommitsNothing(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	c := newCopy(t, root, nil, filepath.Join(root, "lock"))
	err := commitNow(c, "", `{"path":"good","content":"eA=="}
{"path":"parent/file","content":"eA=="}`, writeBackHooks{beforeStage: func() {
		writeFile(t, filepath.Join(root, "parent"), "not a directory")
	}})
	assertFeedback(t, err, c, "refused", "")
	if present(filepath.Join(root, "good")) || entryCount(t, root) != 1 {
		t.Error("a failed staging committed or left files")
	}
}

func TestAPartialCommitNamesWhatWasWrittenAndRemovesTheRest(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	c := newCopy(t, root, nil, filepath.Join(root, "lock"))
	writeFile(t, filepath.Join(root, "deleted"), "old")
	err := commitNow(c, string(copiedLine(t, "deleted", sha256Hex([]byte("old")))), `{"path":"nested/good","content":"eA=="}
{"path":"deleted","deleted":true}
{"path":"blocked","content":"eA=="}`, writeBackHooks{beforeCommit: func() {
		if err := os.Mkdir(filepath.Join(root, "blocked"), 0o777); err != nil {
			t.Error(err)
		}
	}})
	assertFeedback(t, err, c, "partial", "nested/good, deleted")
	if readFile(t, filepath.Join(root, "nested/good")) != "x" || present(filepath.Join(root, "deleted")) ||
		entryCount(t, filepath.Join(root, "nested")) != 1 || entryCount(t, root) != 2 {
		t.Error("the partial commit left the wrong files")
	}
	if info, err := os.Stat(filepath.Join(root, "blocked")); err != nil || !info.IsDir() {
		t.Error("the blocking directory was replaced")
	}
}

func TestAWaitingWriterSeesTheEarlierWritersChange(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "file"), "old")
	c := newCopy(t, root, nil, filepath.Join(root, "lock"))
	baseline := string(copiedLine(t, "file", sha256Hex([]byte("old"))))
	held, err := base.TryLock(c.Lock)
	if held == nil {
		t.Fatal(err)
	}
	waiting := make(chan error, 1)
	go func() { waiting <- writeBackNow(c, baseline, `{"path":"file","content":"c2Vjb25k"}`) }()
	select {
	case err := <-waiting:
		t.Fatalf("the writer did not wait: %v", err)
	case <-time.After(10 * time.Millisecond):
	}
	if err := commitNow(c, baseline, `{"path":"file","content":"Zmlyc3Q="}`, writeBackHooks{}); err != nil {
		t.Fatal(err)
	}
	held.Release()
	assertFeedback(t, <-waiting, c, "conflict", "file")
	if readFile(t, filepath.Join(root, "file")) != "first" {
		t.Error("the waiting writer overwrote the earlier change")
	}
}

func TestColonNamesFollowTheHostPlatform(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"notes/12:00.txt", "C:/relative", "a:stream"} {
		if refused := worktreeName(path, nil, true) != nil; refused != (runtime.GOOS == "windows") {
			t.Errorf("%s refused: %v", path, refused)
		}
	}
}

func TestReservedWindowsNames(t *testing.T) {
	t.Parallel()
	for name, reserved := range map[string]bool{
		"CON": true, "con.txt": true, "Nul .md": true, "COM1": true, "lpt9.log": true, "COM¹": true,
		"conout$": true, "name.": true, "name ": true,
		"COM0": false, "COM10": false, "CONSOLE": false, "file.txt": false, "LPT": false, "COM⁴": false,
	} {
		if reservedOnWindows(name) != reserved {
			t.Errorf("%q reserved: %v", name, !reserved)
		}
	}
}

func TestCaseFoldingMatchesHostAliasesWithoutCollapsingSensitiveNames(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	c := newCopy(t, root, []string{"Straße"}, filepath.Join(root, "lock"))
	aliases := []byte("{\"path\":\"a\",\"content\":\"eA==\"}\n{\"path\":\"A\",\"content\":\"eQ==\"}")
	if _, _, err := worktreeRecords(c, nil, aliases, true); err != nil {
		t.Errorf("a case-sensitive host refused %v", err)
	}
	if _, _, err := worktreeRecords(c, nil, aliases, false); err == nil {
		t.Error("a case-insensitive host took two aliases")
	}
	if worktreeName("STRASSE/file", c.Excluded, false) == nil || worktreeName("STRASSE/file", c.Excluded, true) != nil {
		t.Error("STRASSE is not Straße only where case is ignored")
	}
	unicode := []byte("{\"path\":\"é\",\"content\":\"eA==\"}\n{\"path\":\"e\u0301\",\"content\":\"eQ==\"}")
	if _, _, err := worktreeRecords(c, nil, unicode, false); err == nil {
		t.Error("a case-insensitive host took two spellings of é")
	}
}

func TestWriteBackIsConfinedAndChecksEveryChangeFirst(t *testing.T) {
	t.Parallel()
	temp := t.TempDir()
	root := filepath.Join(temp, "root")
	if err := os.Mkdir(root, 0o777); err != nil {
		t.Fatal(err)
	}
	c := newCopy(t, root, []string{"excluded", "mounted"}, filepath.Join(temp, "lock"))
	if err := writeBackNow(c, "", `{"path":"new/nested","content":"b2s="}`); err != nil {
		t.Fatal(err)
	}
	if readFile(t, filepath.Join(root, "new/nested")) != "ok" {
		t.Error("the new file was not written")
	}
	for _, bad := range []string{"../outside", "/out", ".git/config", "x/../out", "excluded/a", "mounted/a", `x\a`} {
		line, _ := json.Marshal(map[string]string{"path": bad, "content": "eA=="})
		if writeBackNow(c, "", `{"path":"good","content":"eA=="}`+"\n"+string(line)) == nil || present(filepath.Join(root, "good")) {
			t.Errorf("%s was written, or let a good change through", bad)
		}
	}
}

func TestWritesAndDeletesOnlyWhileTheOriginalsMatch(t *testing.T) {
	t.Parallel()
	temp := t.TempDir()
	root := filepath.Join(temp, "root")
	if err := os.Mkdir(root, 0o777); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, "a"), "old")
	c := newCopy(t, root, nil, filepath.Join(temp, "lock"))
	records := string(copiedLine(t, "a", sha256Hex([]byte("old"))))
	changed := `{"path":"a","content":"bmV3"}`
	if err := writeBackNow(c, records, changed); err != nil || readFile(t, filepath.Join(root, "a")) != "new" {
		t.Fatalf("the change was not written: %v", err)
	}
	if writeBackNow(c, records, changed) == nil {
		t.Error("a stale original was written over")
	}
	if err := writeBackNow(c, string(copiedLine(t, "a", sha256Hex([]byte("new")))), `{"path":"a","deleted":true}`); err != nil ||
		present(filepath.Join(root, "a")) {
		t.Errorf("the deletion answered %v", err)
	}
}

func TestUnchangedNamesDoNotBlockOtherChanges(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	c := newCopy(t, root, []string{"mounted"}, filepath.Join(root, "lock"))
	for _, unchanged := range []string{`notes/a\b.md`, "notes/a:b.md", ".git/config", "mounted/a"} {
		if err := writeBackNow(c, string(copiedLine(t, unchanged, sha256Hex([]byte("old")))), `{"path":"good","content":"eA=="}`); err != nil {
			t.Fatalf("%s blocked the change: %v", unchanged, err)
		}
		if readFile(t, filepath.Join(root, "good")) != "x" {
			t.Fatal("the change was not written")
		}
		if err := os.Remove(filepath.Join(root, "good")); err != nil {
			t.Fatal(err)
		}
	}
}

func TestACancelledWaiterNeverChangesHostFiles(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	c := newCopy(t, root, nil, filepath.Join(root, "lock"))
	held, err := base.TryLock(c.Lock)
	if held == nil {
		t.Fatal(err)
	}
	changes := `{"path":"new","content":"eA=="}`
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := WriteBack(ctx, c, nil, []byte(changes)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the cancelled waiter got %v", err)
	}
	// It returned without starting a write-back that could still write.
	held.Release()
	if present(filepath.Join(root, "new")) {
		t.Fatal("the cancelled waiter wrote")
	}
	if err := writeBackNow(c, "", changes); err != nil || readFile(t, filepath.Join(root, "new")) != "x" {
		t.Errorf("the next write-back answered %v", err)
	}
}
