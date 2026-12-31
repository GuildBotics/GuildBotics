package api_test

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/coder/websocket"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/ops/toollogin"
	"guildbotics/go/internal/server/servertest"
	"guildbotics/go/internal/vm"
)

func TestBrowserAuthDialogueSealsLoginAndUpdatesStatus(t *testing.T) {
	t.Parallel()
	f := intelligenceFixture(t, false)
	var called atomic.Int32
	service := &toollogin.Service{
		Data: f.Data(), Keychain: f.Keys, Log: slog.New(slog.DiscardHandler),
		Prepare: func(context.Context, string, string) (vm.Boot, toollogin.Private, error) {
			return vm.Boot{}, func(ctx context.Context, boot vm.Boot, p vm.Process, files map[string][]byte, capture []string, d vm.Dialogue) (vm.PrivateSession, error) {
				called.Add(1)
				if !d.Interactive || len(files) != 0 || len(capture) != 2 || path.Base(capture[0]) != "auth.json" || path.Base(capture[1]) != "agent_id" ||
					!boot.Network.Unrestricted || boot.Network.LocalNetwork || len(boot.Network.HostPorts) != 0 {
					t.Error("interactive login did not start in a private home")
				}
				d.Output([]byte("https://example.test/login device-code"))
				select {
				case <-ctx.Done(): // The files are read back also from a login cancelled.
				case answer := <-d.Input:
					if string(answer) != "synthetic-answer\n" {
						t.Errorf("unexpected login input %q", answer)
					}
				}
				if called.Load() == 4 {
					return vm.PrivateSession{}, errors.New("login failed")
				}
				if called.Load() == 5 {
					return vm.PrivateSession{Ended: vm.Ended{Code: 1}}, nil
				}
				data := []byte(`{"default":{"key":"synthetic","refresh_token":"synthetic-refresh","expires_at":"2100-01-01T00:00:00Z"}}`)
				return vm.PrivateSession{Files: map[string][]byte{capture[0]: data, capture[1]: []byte("synthetic-agent")}}, nil
			}, nil
		},
	}
	seedDiagnosticTool(t, setupFixture{f, ""}, "grok")
	a := api.New(api.Options{Data: f.Data(), Auth: f.Auth, Workspace: f.Workspace(), ToolLogin: service})
	// Use a TCP or in-memory HTTP connection through the same API dispatcher.
	client := basetest.ServeInMemory(t, a.Handler())
	entry := f.Auth.EntryLink("/")
	_, code, _ := strings.Cut(entry.URL, "#")
	cookie, csrf, ok, err := f.Auth.StartSession(code)
	if err != nil || !ok {
		t.Fatalf("start owner session: %v", err)
	}
	endpoint := strings.Replace(servertest.Origin, "http:", "ws:", 1) + api.Prefix + "/intelligences/cli-agents/grok/login"
	credentials := f.Auth.CookieName() + "=" + cookie
	for _, headers := range []http.Header{{"Origin": {servertest.Origin}}, {"Cookie": {credentials}},
		{"Cookie": {credentials}, "Origin": {"http://foreign.test"}}} {
		socket, _, err := websocket.Dial(t.Context(), endpoint, &websocket.DialOptions{HTTPClient: client, HTTPHeader: headers})
		if err == nil {
			socket.CloseNow()
			t.Fatal("an untrusted login WebSocket was accepted")
		}
	}
	options := &websocket.DialOptions{HTTPClient: client, HTTPHeader: http.Header{"Cookie": {credentials}, "Origin": {servertest.Origin}}}
	bad, _, err := websocket.Dial(t.Context(), endpoint, options)
	if err != nil {
		t.Fatal(err)
	}
	if err := bad.Write(t.Context(), websocket.MessageText, []byte(`{"csrf":"invalid"}`)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := bad.Read(t.Context()); err == nil || called.Load() != 0 {
		t.Fatal("handshake or an invalid first message started a login")
	}
	bad.CloseNow()
	begin := func(language string) *websocket.Conn {
		t.Helper()
		good, _, err := websocket.Dial(t.Context(), endpoint, options)
		if err != nil {
			t.Fatal(err)
		}
		first, _ := json.Marshal(map[string]string{"csrf": csrf, "language": language})
		if err := good.Write(t.Context(), websocket.MessageText, first); err != nil {
			t.Fatal(err)
		}
		if kind, data, err := good.Read(t.Context()); err != nil || kind != websocket.MessageBinary ||
			string(data) != "https://example.test/login device-code" {
			t.Fatalf("login prompt: %d %q %v", kind, data, err)
		}
		return good
	}
	login := func(language string, prompted func()) string {
		t.Helper()
		good := begin(language)
		defer good.CloseNow()
		prompted()
		if err := good.Write(t.Context(), websocket.MessageText, []byte("synthetic-answer\n")); err != nil {
			t.Fatal(err)
		}
		kind, data, err := good.Read(t.Context())
		if err != nil || kind != websocket.MessageText || strings.Contains(string(data), "synthetic-refresh") {
			t.Fatalf("login result: %d %q %v", kind, data, err)
		}
		return string(data)
	}
	// A login under way when the saved one is deleted is not saved, also after
	// another login was, which stays.
	tool, _ := toollogin.Find("grok")
	sealed := filepath.Join(f.Data(), "agent_environment", "grok", "login.sealed")
	remove := func() {
		if response := f.Call(t, "DELETE", api.Prefix+"/intelligences/cli-agents/grok/login", nil); response.Status != http.StatusOK {
			t.Fatalf("%d %s", response.Status, response.Body)
		}
	}
	refused := func(language string, prompted func()) {
		t.Helper()
		answer := login(language, prompted)
		if !strings.Contains(answer, `"saved":false`) || !strings.Contains(answer, base.T(language, "intelligences.agent_environment.tool.login_deleted", "tool", "Grok Build")) {
			t.Fatal(answer)
		}
	}
	refused("en", remove)
	if status := service.Status(tool); status.Credentials != "missing" {
		t.Fatalf("%#v", status)
	}
	var kept []byte
	refused("ja", func() {
		remove()
		if answer := login("ja", func() {}); !strings.Contains(answer, `"saved":true`) {
			t.Fatal(answer)
		}
		if kept, err = os.ReadFile(sealed); err != nil {
			t.Fatal(err)
		}
	})
	if answer := login("ja", func() {}); strings.Contains(answer, `"saved":true`) {
		t.Fatal(answer)
	}
	after, err := os.ReadFile(sealed)
	if status := service.Status(tool); err != nil || !bytes.Equal(after, kept) || !status.Saved || status.AuthenticationFailed || called.Load() != 4 {
		t.Fatalf("%v %#v (%d calls)", err, status, called.Load())
	}
	// The reason is about this login, not about the use of the saved one, and
	// one that is told not to be saved is not, whatever could not be written.
	remove()
	area := filepath.Dir(sealed)
	for _, c := range []struct{ key, blocked string }{
		{"login_incomplete", ""}, {"login_not_saved", ".grok/agent_id"}, {"login_not_saved", "authentication-failed"}, {"", ""}, {"login_not_saved", "vault"},
	} {
		blocked := filepath.Join(area, filepath.FromSlash(c.blocked))
		switch c.blocked {
		case "":
		case "vault":
			remove()
			f.Keys.Set(servertest.Locked)
		default:
			_ = os.Remove(blocked)
			if err := os.MkdirAll(filepath.Join(blocked, "kept"), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		want := `"saved":true`
		if c.key != "" {
			want = base.T("ja", "intelligences.agent_environment.tool."+c.key, "tool", "Grok Build")
		}
		answer := login("ja", func() {})
		if saved := service.Status(tool).Saved; !strings.Contains(answer, want) || saved != (c.key == "") {
			t.Errorf("%+v: %s, saved: %t", c, answer, saved)
		}
		if c.blocked != "" && c.blocked != "vault" {
			if err := os.RemoveAll(blocked); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Closing the dialog cancels the login, also when its files were read back.
	f.Keys.Set(servertest.Fixed)
	begin("ja").CloseNow()
	a.Work.Close()
	a.Work.Wait()
	if service.Status(tool).Saved {
		t.Error("a cancelled login was saved")
	}
}

// The owner deletes what the Hub keeps of one tool's login, whether the tool is
// in use or stopped. The choice stays, as does everything kept for other tools.
func TestTheOwnerDeletesTheSavedLoginOfOneTool(t *testing.T) {
	t.Parallel()
	for name, stopped := range map[string]bool{"codex": true, "grok": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newSetupFixture(t, servertest.Options{Package: toolPackage(t)})
			seedDiagnosticTool(t, f, "codex")
			seedDiagnosticTool(t, f, "grok")
			dir := filepath.Join(f.Data(), "agent_environment")
			for _, kept := range []string{"codex/sessions/one", "claude/one", "grok/sessions/one", name + "/authentication-failed"} {
				file := filepath.Join(dir, filepath.FromSlash(kept))
				if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o700), os.WriteFile(file, []byte("synthetic"), 0o600)); err != nil {
					t.Fatal(err)
				}
			}
			saved := func() map[string]string {
				t.Helper()
				files := map[string]string{}
				if err := filepath.WalkDir(dir, func(file string, entry fs.DirEntry, err error) error {
					if err != nil || entry.IsDir() || filepath.Ext(file) == ".lock" {
						return err
					}
					data, err := os.ReadFile(file)
					rel, _ := filepath.Rel(dir, file)
					files[filepath.ToSlash(rel)] = string(data)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				return files
			}
			card := func() map[string]any {
				t.Helper()
				return diagnosticRow(t, f.result(t, "GET", "/intelligences/agent-environment", nil, 200)["tools"], "name", name)
			}
			if stopped {
				terms := card()["terms"].(map[string]any)
				f.result(t, "PUT", "/intelligences/cli-agents/"+name+"/selection",
					map[string]any{"judgment": terms["judgment"], "method": terms["method"], "login": false, "machines": []string{}}, 200)
			}
			before, files := card(), saved()
			if before["credentials"] != "saved" || before["authentication_failed"] != true {
				t.Fatal(before)
			}
			path := "/intelligences/cli-agents/" + name + "/login"
			if response := f.Do(t, f.Request(t, "DELETE", api.Prefix+path, nil)); response.Status != http.StatusUnauthorized {
				t.Fatalf("no credential: %d", response.Status)
			}
			// Only a tool whose login the Hub keeps has one to delete.
			for _, other := range []string{"claude", "unknown"} {
				f.result(t, "DELETE", "/intelligences/cli-agents/"+other+"/login", nil, http.StatusUnprocessableEntity)
			}
			if now := saved(); !maps.Equal(now, files) {
				t.Fatal("a refused request changed what is saved")
			}
			f.result(t, "DELETE", path, nil, 200)
			after := card()
			if after["credentials"] != "missing" || after["credentials_saved"] != false || after["authentication_failed"] != false ||
				!reflect.DeepEqual(after["selection"], before["selection"]) {
				t.Fatal(after)
			}
			delete(files, name+"/login.sealed")
			delete(files, name+"/authentication-failed")
			now := saved()
			files[name+"/login-deleted"] = now[name+"/login-deleted"]
			if !maps.Equal(now, files) {
				t.Fatalf("deleting one login left %v", slices.Sorted(maps.Keys(now)))
			}
		})
	}
}

// What cannot be deleted is never said to be.
func TestALoginThatCannotBeDeletedIsReportedAsSaved(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{Package: toolPackage(t)})
	seedDiagnosticTool(t, f, "grok")
	sealed := filepath.Join(f.Data(), "agent_environment", "grok", "login.sealed")
	// A directory with something in it stands in for a disk that refuses.
	if err := errors.Join(os.Remove(sealed), os.MkdirAll(filepath.Join(sealed, "refuses"), 0o700)); err != nil {
		t.Fatal(err)
	}
	f.result(t, "DELETE", "/intelligences/cli-agents/grok/login", nil, http.StatusInternalServerError)
	if _, err := os.Stat(sealed); err != nil {
		t.Fatal(err)
	}
}
