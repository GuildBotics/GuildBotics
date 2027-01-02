package client

import (
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/protocol"
)

// The forwarded connection normally requires an OS keychain credential.
func TestForwardedCommandUsesTheHubWorkspaceWithoutALocalSelection(t *testing.T) {
	t.Parallel()
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			io.WriteString(w, `{"workspace_id":"hub-workspace","service_instance_id":"fixture","command_time":1}`)
		case "/commands/run":
			var req protocol.RunRequest
			if err := json.UnmarshalRead(r.Body, &req, json.RejectUnknownMembers(true)); err != nil || req.ExpectedWorkspace == nil || *req.ExpectedWorkspace != "hub-workspace" || req.Preflight {
				t.Error("expected the Hub workspace")
			}
			w.WriteHeader(http.StatusConflict)
			io.WriteString(w, `{"message":"fixture refusal"}`)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	}))
	defer peer.Close()
	home := t.TempDir()
	c := commandConnection{
		owner: &OwnerClient{http: peer.Client(), origin: peer.URL, language: "en"},
		data:  filepath.Join(home, "data"), language: "en",
		env: Environment{Cwd: home, Lookup: func(key string) (string, bool) {
			if key == base.UserHomeEnv() {
				return home, true
			}
			return "", false
		}},
	}
	out, err := c.run(t.Context(), RunOptions{Spec: "probe@fixture-agent", Message: func() (string, error) { return "", nil }}, io.Discard)
	if err == nil || err.Error() != "fixture refusal" || out != "" {
		t.Fatalf("result %q %v", out, err)
	}
}
