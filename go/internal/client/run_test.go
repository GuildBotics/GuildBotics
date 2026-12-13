package client

import (
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/protocol"
)

func commandTestPeer(t *testing.T, code int, body string) commandConnection {
	t.Helper()
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(code)
		io.WriteString(w, body)
	}))
	t.Cleanup(peer.Close)
	return commandConnection{
		owner: &OwnerClient{http: peer.Client(), origin: peer.URL, language: "en"},
		data:  t.TempDir(), language: "en",
	}
}

func saveTestReceipt(t *testing.T, data, id string, files map[string]string) string {
	t.Helper()
	root, err := base.Canonicalize(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for file, text := range files {
		if err := os.WriteFile(filepath.Join(root, file), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	copy, err := environment.NewWorktreeCopy(root, "/work", []string{}, filepath.Join(data, "lock"))
	if err != nil {
		t.Fatal(err)
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	upload, err := environment.CaptureWorktreeUpload(base.IsolatedGit{Program: git}, data, copy)
	if err != nil {
		t.Fatal(err)
	}
	if err := saveWriteback(data, id, copy, upload.Copied()); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestCommandReceiptRetainsUncertainResultsAndDropsCompletedOnes(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		code              int
		body              string
		remains, succeeds bool
	}{
		{200, `{"state":"finished","status":500}`, false, false},
		{200, `{"state":"finished","status":200,"result":{"output":"done"}}`, false, true},
		{404, `{"code":"command_result_missing"}`, true, false},
		{500, `{}`, true, false},
		{401, `{}`, true, false},
		{200, `{"state":"broken"}`, true, false},
		{200, `{"state":"finished","status":200,"result":null}`, true, false},
		{200, `{"state":"finished","status":200,"result":{"output":"done","worktree_changes":42}}`, true, false},
	} {
		n := fmt.Sprintf("%d-%s", test.code, test.body)
		t.Run(n, func(t *testing.T) {
			c := commandTestPeer(t, test.code, test.body)
			saveTestReceipt(t, c.data, "run.2", nil)
			for range 2 {
				_, err := c.collect(t.Context(), "run.2", io.Discard)
				if test.succeeds != (err == nil) {
					t.Errorf("status %d: %v", test.code, err)
				}
				if strings.Contains(test.body, `"worktree_changes":42`) &&
					(err == nil || !strings.Contains(err.Error(), "Hub command result") || !strings.Contains(err.Error(), "Go string")) {
					t.Errorf("command result decode failure: %v", err)
				}
				if receipt, err := loadWriteback(c.data, "run.2"); (receipt != nil) != test.remains || err != nil {
					t.Errorf("status %d: retained %t, %v", test.code, receipt != nil, err)
				}
			}
		})
	}
}

func TestCommandSubmissionOnlyDiscardsDefinitiveFailures(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		code    int
		remains bool
	}{{200, true}, {409, false}, {422, false}, {404, false}, {429, false}, {408, true}, {500, true}} {
		t.Run(fmt.Sprint(test.code), func(t *testing.T) {
			c := commandTestPeer(t, test.code, "{}")
			saveTestReceipt(t, c.data, "run.3", nil)
			retry, err := c.submit(t.Context(), protocol.RunRequest{Command: "ask"}, "run.3", false)
			if retry || (err == nil) != (test.code == 200) {
				t.Errorf("retry %t: %v", retry, err)
			}
			if receipt, err := loadWriteback(c.data, "run.3"); (receipt != nil) != test.remains || err != nil {
				t.Errorf("retained %t: %v", receipt != nil, err)
			}
		})
	}
}

func TestReloadedCommandWritebackPreservesAllFilesWhenOneConflicts(t *testing.T) {
	t.Parallel()
	changes := `{"path":"a","content":"bmV3DQo="}` + "\n" + `{"path":"b","content":"bmV3DQo="}`
	c := commandTestPeer(t, 200, fmt.Sprintf(`{"state":"finished","status":200,"result":{"output":"done","worktree_changes":%q}}`, changes))
	root := saveTestReceipt(t, c.data, "run.1", map[string]string{"a": "old\r\n", "b": "old\r\n"})
	file := filepath.Join(root, "b")
	if err := os.WriteFile(file, []byte("edited"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.collect(t.Context(), "run.1", io.Discard); err == nil || !strings.Contains(err.Error(), "b") {
		t.Fatalf("accepted conflict: %v", err)
	}
	if raw, err := os.ReadFile(filepath.Join(root, "a")); err != nil || string(raw) != "old\r\n" {
		t.Fatalf("partial write-back: %q %v", raw, err)
	}
	if err := os.WriteFile(file, []byte("old\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if out, err := c.collect(t.Context(), "run.1", io.Discard); err != nil || out != "done" {
			t.Fatalf("resume: %q %v", out, err)
		}
	}
	for _, name := range []string{"a", "b"} {
		if raw, err := os.ReadFile(filepath.Join(root, name)); err != nil || string(raw) != "new\r\n" {
			t.Errorf("%s: %q %v", name, raw, err)
		}
	}
	if _, err := os.Stat(writebackPath(c.data, "run.1")); !os.IsNotExist(err) {
		t.Errorf("receipt survives completion: %v", err)
	}
}

func TestReloadedCommandWritebackRefusesAReplacedRootAndInvalidIDs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Rust records the directory's identity on Unix")
	}
	t.Parallel()
	c := commandTestPeer(t, 200, `{"state":"finished","status":200,"result":{"output":"done","worktree_changes":""}}`)
	root := saveTestReceipt(t, c.data, "run.1", nil)
	if err := os.Rename(root, root+"-moved"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root + "-moved") })
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := c.collect(t.Context(), "run.1", io.Discard); err == nil || !strings.Contains(err.Error(), "Working directory was replaced") {
		t.Fatalf("replaced root: %v", err)
	}
	for _, id := range []string{"", "../escape", "..", "."} {
		if _, err := c.collect(t.Context(), id, io.Discard); err == nil || err.Error() != base.T("en", "cli.run.invalid_id") {
			t.Errorf("unsafe receipt ID %q: %v", id, err)
		}
	}
}

type commandRoundTrip func(*http.Request) (*http.Response, error)

func (f commandRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCommandSubmissionAllowsFullHistoryAndNetworkTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clock := time.Now()
		client := &http.Client{Transport: commandRoundTrip(func(r *http.Request) (*http.Response, error) {
			deadline, ok := r.Context().Deadline()
			if !ok || !deadline.Equal(clock.Add(protocol.HistoryTimeout+10*time.Second)) {
				t.Errorf("submission deadline %v", deadline)
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("{}"))}, nil
		})}
		c := commandConnection{owner: &OwnerClient{http: client, origin: "http://127.0.0.1:8765"}}
		if _, err := c.submit(t.Context(), protocol.RunRequest{Command: "ask"}, "run.1", false); err != nil {
			t.Fatal(err)
		}
	})
}

func TestForwardedCommandResumesWithoutLookingForALocalWorkspace(t *testing.T) {
	t.Parallel()
	for _, interrupted := range []bool{false, true} {
		t.Run(fmt.Sprint(interrupted), func(t *testing.T) {
			top, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			source := filepath.Join(top, "work")
			if err := os.Mkdir(source, 0o700); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(source, "file")
			if err := os.WriteFile(file, []byte("before"), 0o600); err != nil {
				t.Fatal(err)
			}
			git, err := exec.LookPath("git")
			if err != nil {
				t.Fatal(err)
			}
			guest, err := environment.GuestPath(source)
			if err != nil {
				t.Fatal(err)
			}
			var mu sync.Mutex
			id := ""
			fail := interrupted
			submissions := 0
			peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch r.URL.Path {
				case "/health":
					io.WriteString(w, `{"workspace_id":"hub-workspace","service_instance_id":"fixture","command_time":1}`)
				case "/commands/run":
					var req protocol.RunRequest
					if err := json.UnmarshalRead(r.Body, &req); err != nil || req.ExpectedWorkspace == nil || *req.ExpectedWorkspace != "hub-workspace" ||
						req.ClientCwd == nil || *req.ClientCwd != guest || req.Cwd != nil {
						t.Errorf("run request: %+v, %v", req, err)
					}
					if req.Preflight {
						fmt.Fprintf(w, `{"output":%q}`, `{"read_only":false,"person":"fixture-agent","remotes":[]}`)
						return
					}
					submissions++
					if req.Upload == nil || !strings.Contains(string(*req.Upload), `"path":"file"`) || req.RequestID == nil {
						t.Error("forwarded command lost its working file or receipt")
						http.Error(w, "bad request", 400)
						return
					}
					id = *req.RequestID
					io.WriteString(w, `{"state":"running"}`)
				default:
					if r.URL.Path != "/commands/runs/"+id {
						t.Errorf("unexpected path: %s", r.URL.Path)
					}
					if fail {
						fail = false
						w.WriteHeader(503)
						io.WriteString(w, "{}")
						return
					}
					const change = `{"path":"file","content":"YWZ0ZXI="}`
					fmt.Fprintf(w, `{"state":"finished","status":200,"result":{"output":"done","worktree_changes":%q}}`, change)
				}
			}))
			defer peer.Close()
			c := commandConnection{owner: &OwnerClient{http: peer.Client(), origin: peer.URL, language: "en"}, data: filepath.Join(top, "client-data"),
				language: "en", env: Environment{Cwd: source, Git: git, Lookup: func(name string) (string, bool) {
					if name == base.UserHomeEnv() {
						return filepath.Join(top, "home"), true
					}
					return "", false
				}}}
			out, err := c.run(t.Context(), RunOptions{Spec: "probe@fixture-agent", Cwd: source, Message: func() (string, error) { return "", nil }}, io.Discard)
			mu.Lock()
			receipt, count := id, submissions
			mu.Unlock()
			if count != 1 {
				t.Fatalf("submissions %d: %v", count, err)
			}
			if interrupted {
				if err == nil {
					t.Fatal("an unavailable receipt was accepted")
				}
				if raw, readErr := os.ReadFile(file); string(raw) != "before" || readErr != nil {
					t.Fatalf("file changed before resume: %q %v", raw, readErr)
				}
				out, err = c.collect(t.Context(), receipt, io.Discard)
			}
			if err != nil || out != "done" {
				t.Fatalf("result %q %v", out, err)
			}
			if raw, err := os.ReadFile(file); string(raw) != "after" || err != nil {
				t.Errorf("writeback %q %v", raw, err)
			}
		})
	}
}

func TestUploadLimitNamesTheCostsAndAlternativeInBothLanguages(t *testing.T) {
	t.Parallel()
	failure := (&environment.WorktreeCaptureError{Files: 123, History: 456}).Failure()
	for lang, want := range map[string]string{"en": "smaller working directory", "ja": "小さい作業ディレクトリ"} {
		text := failure.Text(lang)
		for _, value := range []string{"123", "456", "16777216", want} {
			if !strings.Contains(text, value) || strings.Contains(text, "%{") {
				t.Errorf("%s: %s", lang, text)
			}
		}
	}
}
