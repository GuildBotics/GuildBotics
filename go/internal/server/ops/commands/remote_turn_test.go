package commands

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sync/atomic"
	"testing"

	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/server/ops/toollogin"
)

// A turn of a run on another machine is given its login's files to write
// there, none on the Hub's mount; and a resumable conversation is saved
// only once the runner's session files are on the Hub.
func TestARemoteTurnGetsItsLoginFilesAndSavesItsSessionAfterTheRunnersFiles(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	tool, _ := toollogin.Find("grok")
	// Exercise the CA delivery contract with a TLS gateway for Grok.
	tool.Provision.Broker.TLS = true
	type asked struct{ tool, id string }
	checkpoints := make(chan asked, 4)
	var persistNow atomic.Bool
	var workspace string
	loan, call := testHostTurns(t, ctx, tool, nil, func(t *turns) {
		workspace = t.workspace
		t.started = &Started{}
		t.command = environment.Command{Workspace: t.workspace, PersonID: "aiko", WorkKind: "ticket", WorkIdentity: "fixture"}
		t.tools = map[string]bool{"grok": true}
		t.checkpoint = func(_ context.Context, tool, id string, persist func() (any, error)) (any, error) {
			checkpoints <- asked{tool, id}
			if !persistNow.Load() {
				return nil, nil
			}
			return persist()
		}
	})
	mounts, err := loan.Mounts(false)
	if err != nil {
		t.Fatal(err)
	}

	begin := call(ctx, "begin_turn", `{"tool":"grok","cwd":"/work"}`)
	if begin.err != nil || begin.code != http.StatusOK || begin.result.Grant == "" {
		t.Fatalf("begin_turn status = %d, error = %v", begin.code, begin.err)
	}
	root := begin.result.Env[tool.Provision.RootEnv]
	turnCA(t, begin.result)
	auth := path.Join(root, "stand-in.json")
	if begin.result.Files[auth] == "" {
		t.Fatalf("the turn was not given its login: %v", begin.result.Files)
	}
	for _, mount := range mounts {
		if mount.Guest == root {
			if _, err := os.Lstat(filepath.Join(mount.Host, "stand-in.json")); err == nil {
				t.Fatal("the login was written on the Hub's mount")
			}
		}
	}
	if ended := call(ctx, "end_turn", fmt.Sprintf(`{"turn_grant":%q}`, begin.result.Grant)); ended.code != http.StatusOK {
		t.Fatalf("end_turn status = %d", ended.code)
	}

	key := map[string]any{"person_id": "aiko", "adapter": "grok", "work_kind": "ticket", "work_identity": "fixture"}
	save := func(id string) turnResponse {
		data, err := json.Marshal(map[string]any{"record": map[string]any{"key": key, "healthy": true, "provider_session_id": id}})
		if err != nil {
			t.Fatal(err)
		}
		return call(ctx, "save", string(data))
	}
	// A provider may not have written its history yet: the record stays
	// as sent, and nothing is saved.
	if saved := save("session-1"); saved.code != http.StatusOK || saved.result.SessionID != "session-1" || saved.result.UpdatedAt != "" {
		t.Fatalf("save status = %d, %+v", saved.code, saved.result)
	}
	if got := <-checkpoints; got != (asked{"grok", "session-1"}) {
		t.Fatalf("checkpoint %+v", got)
	}
	if _, found, err := ProviderSessionID(workspace, "aiko", "grok", "ticket", "fixture"); err != nil || found {
		t.Fatalf("a record was saved before the runner's files: %v", err)
	}
	persistNow.Store(true)
	if saved := save("session-1"); saved.code != http.StatusOK || saved.result.UpdatedAt == "" {
		t.Fatalf("save status = %d, %+v", saved.code, saved.result)
	}
	<-checkpoints
	if id, found, err := ProviderSessionID(workspace, "aiko", "grok", "ticket", "fixture"); err != nil || !found || id != "session-1" {
		t.Fatalf("the record was not saved: %q %v", id, err)
	}
	if refused := save("../escape"); refused.code != http.StatusForbidden {
		t.Fatalf("an invalid session id was taken: %d", refused.code)
	}
	if len(checkpoints) != 0 {
		t.Fatal("an invalid session id reached the runner")
	}
}
