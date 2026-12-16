package client

import (
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/protocol"
)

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
					if err := json.UnmarshalRead(r.Body, &req, json.RejectUnknownMembers(true)); err != nil || req.ExpectedWorkspace == nil || *req.ExpectedWorkspace != "hub-workspace" ||
						req.Preflight || req.RequestID == nil || req.Command != "probe" || req.Person == nil || *req.Person != "fixture-agent" {
						t.Errorf("invalid run request: %+v %v", req, err)
						http.Error(w, "invalid", 400)
						return
					}
					submissions++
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
					io.WriteString(w, "{\"state\":\"finished\",\"status\":200,\"result\":{\"output\":\"done\"}}")
				}
			}))
			defer peer.Close()
			c := commandConnection{owner: &OwnerClient{http: peer.Client(), origin: peer.URL, language: "en"}, data: filepath.Join(top, "client-data"),
				language: "en", env: Environment{Cwd: source, Lookup: func(name string) (string, bool) {
					if name == base.UserHomeEnv() {
						return filepath.Join(top, "home"), true
					}
					return "", false
				}}}
			out, err := c.run(t.Context(), RunOptions{Spec: "probe@fixture-agent", Message: func() (string, error) { return "", nil }}, io.Discard)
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
			if raw, err := os.ReadFile(file); string(raw) != "before" || err != nil {
				t.Errorf("writeback %q %v", raw, err)
			}
		})
	}
}
