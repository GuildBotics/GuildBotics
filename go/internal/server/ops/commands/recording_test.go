package commands

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/host"
	"guildbotics/go/internal/observability"
)

func TestHostConversationWritesAndRotatesOnlyItsBoundWork(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	now := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	settings := Setting{Workspace: root, Now: func() time.Time { return now }, Recorder: observability.NewRecorder(slog.New(slog.DiscardHandler))}
	command := environment.Command{PersonID: "mira", WorkKind: "ticket", WorkIdentity: "ticket-a", Name: "fixture"}
	started := &Started{setting: settings, command: command}
	state := &turns{started: started, command: command, workspace: root, lang: "en", tools: map[string]bool{"codex": true}}
	window, err := host.OpenWindow(state.call, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = window.Close() })
	call := func(op string, data map[string]any) (int, map[string]any) {
		t.Helper()
		body, err := base.CompactJSON(data)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequestWithContext(context.Background(), "POST", fmt.Sprintf("http://127.0.0.1:%d/host/%s", window.Guest().Port, op), strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+window.Guest().Token)
		req.Header.Set("Content-Type", "application/json")
		reply, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer reply.Body.Close()
		var payload struct {
			Result map[string]any
			Error  struct{ Message string }
		}
		if err := json.UnmarshalRead(reply.Body, &payload, json.MatchCaseInsensitiveNames(true)); err != nil {
			t.Fatal(err)
		}
		if payload.Result == nil {
			return reply.StatusCode, map[string]any{"message": payload.Error.Message}
		}
		return reply.StatusCode, payload.Result
	}
	key := map[string]any{"person_id": "mira", "work_kind": "ticket", "work_identity": "ticket-a", "adapter": "codex"}
	code, record := call("resolve", map[string]any{"key": key, "policy": "auto", "model": "fixture-model"})
	if code != 200 || record["provider_session_id"] != "" || record["generation"] != float64(0) || record["model"] != "fixture-model" {
		t.Fatal(code, record)
	}
	record["provider_session_id"] = "provider-session"
	if code, _ := call("save", map[string]any{"record": record}); code != 200 {
		t.Fatal(code)
	}
	code, record = call("resolve", map[string]any{"key": key, "policy": "resume", "model": ""})
	if code != 200 || record["provider_session_id"] != "provider-session" {
		t.Fatal(code, record)
	}
	if code, _ := call("mark_unhealthy", map[string]any{"record": record, "reason": "turn_failed"}); code != 200 {
		t.Fatal(code)
	}
	if code, _ := call("resolve", map[string]any{"key": key, "policy": "resume", "model": ""}); code == 200 {
		t.Fatal("an unhealthy conversation resumed")
	}
	code, fresh := call("resolve", map[string]any{"key": key, "policy": "auto", "model": ""})
	if code != 200 || fresh["generation"] != float64(1) || fresh["provider_session_id"] != "" || fresh["rotation_reason"] != "turn_failed" {
		t.Fatal(code, fresh)
	}
	key["adapter"] = "another-adapter"
	if code, _ := call("resolve", map[string]any{"key": key, "policy": "auto", "model": ""}); code == 200 {
		t.Fatal("an unconfigured adapter was accepted")
	}
	key["adapter"] = "codex"
	key["work_identity"] = "another-ticket"
	if code, _ := call("resolve", map[string]any{"key": key, "policy": "auto", "model": ""}); code == 200 {
		t.Fatal("another conversation was accepted")
	}
	files, err := filepath.Glob(filepath.Join(root, ".guildbotics/local/agent-runtime/conversations/mira/codex/*.json"))
	if err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	raw, err := os.ReadFile(files[0])
	if err != nil || !strings.Contains(string(raw), `"version":1`) {
		t.Fatal("missing persisted conversation version")
	}
	if err := os.WriteFile(files[0], []byte("["), 0o600); err != nil {
		t.Fatal(err)
	}
	key["work_identity"] = "ticket-a"
	code, failure := call("resolve", map[string]any{"key": key, "policy": "auto"})
	message := stringField(failure, "message")
	if code == 200 || !strings.Contains(message, files[0]) || !strings.Contains(message, "Go map") {
		t.Fatalf("conversation decode failure: %d %s", code, message)
	}
	if _, found, err := ProviderSessionID(root, "mira", "codex", "ticket", "ticket-a"); found || err == nil ||
		!strings.Contains(err.Error(), files[0]) || !strings.Contains(err.Error(), "Go map") {
		t.Fatalf("provider session decode failure: found=%t, err=%v", found, err)
	}
}

// Claude Code goes on with a conversation only where it is: with another disk,
// that of another machine or of a later sign-in, the work starts a new one. Its
// session files never come to the Hub.
func TestAConversationOfClaudeCodeGoesOnOnlyOnItsDisk(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	command := environment.Command{Workspace: root, PersonID: "mira", WorkKind: "ticket", WorkIdentity: "ticket-a", Claude: &environment.Claude{}}
	turnsOn := func(t *testing.T, command environment.Command, disk string) func(call, data string) map[string]any {
		state := &turns{started: &Started{}, command: command, workspace: root, lang: "en", tools: map[string]bool{"claude": true},
			claudeDisk: disk, checkpoint: func(context.Context, string, string, func() (any, error)) (any, error) {
				t.Error("the session was taken off its machine")
				return nil, nil
			}}
		return func(call, data string) map[string]any {
			t.Helper()
			answer, failure := state.call(t.Context(), call, jsontext.Value(data))
			if failure != nil {
				t.Fatalf("%s on %q: %v", call, disk, failure)
			}
			return answer.(map[string]any)
		}
	}
	const key = `"key":{"person_id":"mira","work_kind":"ticket","work_identity":"ticket-a","adapter":"claude"}`
	const resolve = "{" + key + `,"policy":"auto","model":""}`
	here := turnsOn(t, command, "disk-1")
	chat := command
	chat.WorkKind, chat.WorkIdentity, chat.RunID = "chat", "thread", "chat-run"
	const chatKey = `"key":{"person_id":"mira","work_kind":"chat","work_identity":"thread","adapter":"claude"}`
	t.Run("concurrent", func(t *testing.T) {
		t.Run("chat", func(t *testing.T) {
			t.Parallel()
			turnsOn(t, chat, "disk-1")("save", `{"record":{`+chatKey+`,"last_run_id":"chat-run","healthy":true,"provider_session_id":"session-1"}}`)
		})
		t.Run("ticket", func(t *testing.T) {
			t.Parallel()
			other := command
			other.WorkIdentity = "ticket-b"
			turnsOn(t, other, "disk-1")("save", `{"record":{`+strings.Replace(key, "ticket-a", "ticket-b", 1)+`,"healthy":true,"provider_session_id":"session-2"}}`)
		})
	})
	if err := (&Started{command: chat}).handoffConversation([][2]string{{"ticket", "ticket-a"}}); err != nil {
		t.Fatal(err)
	}
	if again := here("resolve", resolve); again["provider_session_id"] != "session-1" || again[claudeDiskField] != nil {
		t.Errorf("on its disk: %v", again)
	}
	// A read-only command has none.
	for _, disk := range []string{"disk-2", ""} {
		if fresh := turnsOn(t, command, disk)("resolve", resolve); fresh["provider_session_id"] != "" || fresh["rotation_reason"] != "other_machine" {
			t.Errorf("on %q: %v", disk, fresh)
		}
	}
}

// A command's session admits the conversations of the AI CLI tools its
// member's brains name, as the member's configuration resolves them, and no
// other tool's.
func TestACommandSessionAdmitsTheConversationsOfItsMembersAiCliTools(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	roots := config.CommandRoots{Config: filepath.Join(root, ".guildbotics", "config"), Templates: filepath.Join(root, "templates")}
	identity := filepath.Join(root, "identity")
	for name, content := range map[string]string{
		filepath.Join(roots.Config, "team", "project.yml"):                                           "language: en\n",
		filepath.Join(roots.Config, "team", "members", "mira", "member.yml"):                         "is_active: true\n",
		filepath.Join(roots.Config, "intelligences", "brain_mapping.yml"):                            "default: {kind: ai_cli, cli_agent: default}\n",
		filepath.Join(roots.Config, "intelligences", "cli_agent_mapping.yml"):                        "default: cli_agents/codex/default.yml\n",
		filepath.Join(roots.Config, "intelligences", "cli_agents", "codex", "default.yml"):           "parameters: {}\n",
		filepath.Join(identity, ".guildbotics", "config", "team", "members", "mira", "identity.yml"): "person_id: mira\nname: Mira\n",
	} {
		if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	resolved, err := config.ResolveGuest(roots, root, identity, "mira")
	if err != nil {
		t.Fatal(err)
	}
	command := environment.Command{Workspace: root, PersonID: "mira", WorkKind: "ticket", WorkIdentity: "ticket-a"}
	started := &Started{runner: &Runner{}, setting: Setting{Workspace: root}, command: command}
	session, closeSession, err := started.commandSession(t.Context(), command, &resolved, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeSession)
	resolve := func(adapter string) int {
		t.Helper()
		body := fmt.Sprintf(`{"key":{"person_id":"mira","work_kind":"ticket","work_identity":"ticket-a","adapter":%q},"policy":"auto","model":"fixture-model"}`, adapter)
		req, err := http.NewRequestWithContext(t.Context(), "POST", fmt.Sprintf("http://127.0.0.1:%d/host/resolve", session.Window.Port), strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+session.Window.Token)
		req.Header.Set("Content-Type", "application/json")
		reply, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		reply.Body.Close()
		return reply.StatusCode
	}
	if code := resolve("codex"); code != http.StatusOK {
		t.Fatalf("the member's tool was refused: %d", code)
	}
	if code := resolve("grok"); code != http.StatusForbidden {
		t.Fatalf("another tool was admitted: %d", code)
	}
}

func TestChatConversationFollowsThePull(t *testing.T) {
	root := t.TempDir()
	c := environment.Command{Workspace: root, PersonID: "mira", WorkKind: "chat", WorkIdentity: "thread", RunID: "chat-run"}
	s := &Started{command: c}
	key := map[string]any{"person_id": "mira", "adapter": "codex", "work_kind": "chat", "work_identity": "thread"}
	path := filepath.Join(root, ".guildbotics/local/agent-runtime/conversations/mira/codex", digestConversation(key)+".json")
	raw, err := base.EncodeJSON(map[string]any{"key": key, "version": 1, "provider_session_id": "fixture", "last_run_id": c.RunID})
	if err != nil {
		t.Fatal(err)
	}
	if err = base.AtomicWriteMode(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err = s.handoffConversation([][2]string{{"pull_request", "pull"}}); err != nil {
		t.Fatal(err)
	}
	if id, ok, err := ProviderSessionID(root, "mira", "codex", "pull_request", "pull"); err != nil || !ok || id != "fixture" {
		t.Fatal(id, ok, err)
	}
	if _, found, err := base.ReadIfPresent(path); err != nil || found {
		t.Fatal(found, err)
	}
}
