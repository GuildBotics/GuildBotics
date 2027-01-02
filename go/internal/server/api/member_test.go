package api_test

import (
	"bytes"
	"encoding/json/v2"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/servertest"
	"guildbotics/go/internal/workspace"
)

func memberResult(t *testing.T, response servertest.Response) protocol.MemberResult {
	t.Helper()
	var result protocol.MemberResult
	if response.Status != http.StatusOK || response.Header.Get("Content-Type") != "application/octet-stream" ||
		!bytes.HasSuffix(response.Body, []byte{'\n'}) || json.Unmarshal(response.Body, &result) != nil {
		t.Fatalf("member transport = %d %v %q", response.Status, response.Header, response.Body)
	}
	return result
}

func TestMemberImmediatelyAfterFirstProjectSetup(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{NoWorkspace: true})
	f.init(t, nil)
	// A local client reads the persisted selection and ID without calling /health.
	root, err := workspace.ReadActive(f.Data())
	if err != nil || root != f.Workspace() {
		t.Fatalf("selected workspace = %q, %v", root, err)
	}
	id, found, err := workspace.ReadWorkspaceIdentity(root)
	if err != nil || !found {
		t.Fatalf("identity after setup: found=%v err=%v", found, err)
	}
	request := protocol.MemberRequest{Version: base.BuildVersion(), WorkspaceID: id.WorkspaceID, Arguments: []string{"help"}}
	if result := memberResult(t, f.Call(t, "POST", api.Prefix+"/member/run", request)); result.ExitCode != 0 {
		t.Fatal(result.Stderr)
	}
}

func TestMemberPlanAndRunShareGrammarAndFraming(t *testing.T) {
	f := servertest.New(t, servertest.Options{})
	health := f.Call(t, "GET", api.Prefix+"/health", nil).JSON(t)
	request := protocol.MemberRequest{Version: base.BuildVersion(), WorkspaceID: health["workspace_id"].(string),
		Arguments: []string{"ticket", "create", "--person", "alex", "--tracker", "o/r", "--title", "--content-file", "--content-file=caller.md"}}
	result := memberResult(t, f.Call(t, "POST", api.Prefix+"/member/plan", request))
	plan, _ := result.Metadata["plan"].(map[string]any)
	args, _ := plan["arguments"].([]any)
	if result.ExitCode != 0 || len(args) != 9 || args[7] != "--content-file" || args[8] != "--content-stdin" || plan["content_file"] != "caller.md" {
		t.Fatalf("%#v", result)
	}
	result = memberResult(t, f.Call(t, "POST", api.Prefix+"/member/run", request))
	if result.ExitCode != 2 || result.Stdout != "" || !strings.Contains(result.Stderr, base.T("en", "cli.member.content.file_in_environment")) {
		t.Fatalf("%#v", result)
	}
	request.Arguments = []string{"memory", "recall", "--person", "alex", "--help"}
	p := memberResult(t, f.Call(t, "POST", api.Prefix+"/member/plan", request))
	h := memberResult(t, f.Call(t, "POST", api.Prefix+"/member/run", request))
	got := p.Metadata["plan"].(map[string]any)["result"].(map[string]any)["stdout"]
	if h.Stdout != got || !strings.Contains(h.Stdout, "--limit <VALUE> [default: 20; 1<=x<=200]") {
		t.Fatalf("help: %#v %#v", p, h)
	}
	for _, c := range []struct {
		stdin bool
		key   string
	}{{false, "required"}, {true, "empty"}} {
		request.Arguments = []string{"ticket", "comment", "--person", "alex", "--url", "test"}
		if c.stdin {
			request.Arguments = append(request.Arguments, "--content-stdin")
		}
		result = memberResult(t, f.Call(t, "POST", api.Prefix+"/member/run", request))
		if result.ExitCode != 2 || !strings.Contains(result.Stderr, base.T("en", "cli.member.content."+c.key)) {
			t.Errorf("content %s: %#v", c.key, result)
		}
	}
	// A current workspace's Git work is the client's, as the plan tells it.
	request.Arguments = []string{"git", "push", "--person", "alex", "--workspace-mode=current", "--repo-path", "."}
	plan, _ = memberResult(t, f.Call(t, "POST", api.Prefix+"/member/plan", request)).Metadata["plan"].(map[string]any)
	if git, _ := plan["git"].(map[string]any); git["operation"] != "push" || git["repo_path"] != "." {
		t.Errorf("current workspace plan: %v", plan)
	}
}

func TestMemberAuthorityAndMalformedTransfersRefuseBeforeDispatch(t *testing.T) {
	f := servertest.New(t, servertest.Options{})
	health := f.Call(t, "GET", api.Prefix+"/health", nil).JSON(t)
	for _, tc := range []struct{ version, workspace, code string }{
		{"old", health["workspace_id"].(string), "member_version_mismatch"},
		{base.BuildVersion(), "another-workspace", "member_workspace_mismatch"},
	} {
		request := protocol.MemberRequest{Version: tc.version, WorkspaceID: tc.workspace, Arguments: []string{"help"}}
		res := f.Call(t, "POST", api.Prefix+"/member/plan", request, "X-Guildbotics-Language", "ja")
		if res.Status != http.StatusConflict || res.JSON(t)["code"] != tc.code {
			t.Fatalf("%d %s", res.Status, res.Body)
		}
	}
	request := map[string]any{"version": base.BuildVersion(), "workspace_id": health["workspace_id"], "arguments": []string{"help"}, "run_id": "unknown"}
	bad := f.Call(t, "POST", api.Prefix+"/member/run", request)
	if bad.Status != http.StatusUnprocessableEntity || bad.JSON(t)["code"] != "member_invalid_request" {
		t.Fatalf("%d %s", bad.Status, bad.Body)
	}
	delete(request, "run_id")
	line, _ := base.CompactJSON(request)
	bad = f.Call(t, "POST", api.Prefix+"/member/run", line+"\n", "Content-Type", "application/octet-stream")
	if bad.Status != http.StatusUnprocessableEntity || bad.JSON(t)["code"] != "member_invalid_request" {
		t.Fatalf("%d %s", bad.Status, bad.Body)
	}
	tooBig := f.Call(t, "POST", api.Prefix+"/member/git", strings.Repeat(" ", protocol.MaxMemberRequest+1)+"\n", "Content-Type", "application/octet-stream")
	if tooBig.Status != http.StatusRequestEntityTooLarge || tooBig.JSON(t)["code"] != "member_request_too_large" {
		t.Fatalf("%d %s", tooBig.Status, tooBig.Body)
	}
}

func TestMemberWorkspaceAndStoppingGuidanceFollowServerState(t *testing.T) {
	for _, lang := range []string{"en", "ja"} {
		f := servertest.New(t, servertest.Options{NoWorkspace: true})
		request := protocol.MemberRequest{Version: base.BuildVersion(), WorkspaceID: "missing", Arguments: []string{"help"}}
		unselected := f.Call(t, "POST", api.Prefix+"/member/plan", request, "X-Guildbotics-Language", lang)
		if unselected.Status != http.StatusConflict || unselected.JSON(t)["message"] != base.T(lang, "app_api.errors.member_workspace_mismatch", "workspace", "—") {
			t.Fatalf("%d %s", unselected.Status, unselected.Body)
		}
	}
	f := servertest.New(t, servertest.Options{})
	health := f.Call(t, "GET", api.Prefix+"/health", nil).JSON(t)
	request := protocol.MemberRequest{Version: health["version"].(string), WorkspaceID: health["workspace_id"].(string), Arguments: []string{"help"}}
	f.API.Shutdown.Request(false)
	if result := memberResult(t, f.Call(t, "POST", api.Prefix+"/member/run", request)); result.ExitCode != 0 || !strings.Contains(result.Stdout, "ticket") {
		t.Fatalf("%#v", result)
	}
	f.API.MemberWork.Close()
	stopped := f.Call(t, "POST", api.Prefix+"/member/run", request, "X-Guildbotics-Language", "ja")
	if stopped.Status != http.StatusConflict || stopped.JSON(t)["message"] != base.T("ja", "app_api.errors.member_backend_closing") {
		t.Fatalf("%d %s", stopped.Status, stopped.Body)
	}
}

func TestMemberAttachmentTransportUsesAnIndependentSizeAndDispatch(t *testing.T) {
	f := servertest.New(t, servertest.Options{})
	health := f.Call(t, "GET", api.Prefix+"/health", nil).JSON(t)
	request := protocol.MemberRequest{Version: base.BuildVersion(), WorkspaceID: health["workspace_id"].(string),
		Arguments: []string{"ticket", "attachment", "upload", "--person", "alex", "--repo", "acme/demo", "--file", "synthetic.png"}}
	line, _ := base.CompactJSON(request)
	binary := line + "\n" + strings.Repeat("x", protocol.MaxMemberAttachment+1)
	tooBig := f.Call(t, "POST", api.Prefix+"/member/run", binary, "Content-Type", "application/octet-stream")
	if tooBig.Status != http.StatusRequestEntityTooLarge || tooBig.JSON(t)["code"] != "member_attachment_too_large" {
		t.Fatalf("%d %s", tooBig.Status, tooBig.Body)
	}
	wrongRoute := f.Call(t, "POST", api.Prefix+"/member/git", line+"\n", "Content-Type", "application/octet-stream")
	if wrongRoute.Status != http.StatusUnprocessableEntity || wrongRoute.JSON(t)["code"] != "member_invalid_request" {
		t.Fatalf("%d %s", wrongRoute.Status, wrongRoute.Body)
	}
}

func TestMemberTimeoutReturns124AndKeepsTheStartedWorkTracked(t *testing.T) {
	f := servertest.New(t, servertest.Options{MemberTimeout: 30 * time.Millisecond})
	configFile := func(root, relative, text string) {
		path := filepath.Join(root, ".guildbotics", "config", "team", relative)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	identityRoot := filepath.Join(f.Root, "identity")
	configFile(f.Workspace(), "project.yml", "language: en\n")
	configFile(f.Workspace(), "members/alex/member.yml", "is_active: true\n")
	configFile(identityRoot, "members/alex/identity.yml", "person_id: alex\nname: Alex\nperson_type: agent\n")
	health := f.Call(t, "GET", api.Prefix+"/health", nil).JSON(t)
	writes := base.NewSharedWrites(identityRoot, f.Workspace())
	locked, release := make(chan struct{}), make(chan struct{})
	finished := make(chan error, 1)
	go func() {
		finished <- writes.Transaction(func(*base.Writer) error {
			close(locked)
			<-release
			return nil
		})
	}()
	<-locked
	// A running task can still persist its result after normal work closes.
	f.API.Shutdown.Request(false)
	f.API.Work.Close()
	request := protocol.MemberRequest{Version: base.BuildVersion(), WorkspaceID: health["workspace_id"].(string),
		Arguments: []string{"memory", "record", "--person", "alex", "--title", "After the response", "--content-stdin"},
		Stdin:     "The worker still owns the accepted operation.",
	}
	response := f.Call(t, "POST", api.Prefix+"/member/run", request, "X-Guildbotics-Language", "ja")
	close(release)
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	result := memberResult(t, response)
	if result.ExitCode != 124 || result.Stdout != "" || result.Stderr != base.T("ja", "app_api.errors.member_timed_out") {
		t.Fatalf("%#v", result)
	}
	f.API.MemberWork.Close()
	f.API.MemberWork.Wait()
	documents, err := os.ReadDir(filepath.Join(f.Workspace(), ".guildbotics/state/documents/personal/alex"))
	if err != nil || len(documents) != 1 {
		t.Fatalf("%v %v", documents, err)
	}
}

func TestBadWorkspaceIdentityDisablesMemberWithoutChangingRecovery(t *testing.T) {
	f := servertest.New(t, servertest.Options{})
	path := workspace.WorkspaceIdentityPath(f.Workspace())
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("not json"), 0600); err != nil {
		t.Fatal(err)
	}
	request := protocol.MemberRequest{Version: base.BuildVersion(), WorkspaceID: "broken", Arguments: []string{"help"}}
	got := f.Call(t, "POST", api.Prefix+"/member/plan", request)
	if got.Status != http.StatusConflict || got.JSON(t)["code"] != "member_workspace_mismatch" {
		t.Fatalf("%d %s", got.Status, got.Body)
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != "not json" {
		t.Fatalf("%q %v", raw, err)
	}
	if f.API.Selected().Workspace != f.Workspace() {
		t.Fatal("the damaged identity discarded the selected workspace")
	}
}
