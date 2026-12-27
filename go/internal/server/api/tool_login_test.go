package api_test

import (
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"log/slog"
	"net/http"
	"path"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/environment/choicetest"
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
				if !d.Interactive || len(files) != 0 || len(capture) != 1 || path.Base(capture[0]) != "auth.json" ||
					!boot.Network.Unrestricted || boot.Network.LocalNetwork || len(boot.Network.HostPorts) != 0 {
					t.Error("interactive login did not start in a private home")
				}
				d.Output([]byte("https://example.test/login device-code"))
				select {
				case <-ctx.Done():
					return vm.PrivateSession{}, ctx.Err()
				case answer := <-d.Input:
					if string(answer) != "synthetic-answer\n" {
						t.Errorf("unexpected login input %q", answer)
					}
				}
				claims, _ := json.Marshal(map[string]int64{"exp": time.Now().Add(time.Hour).Unix()})
				token := "test." + base64.RawURLEncoding.EncodeToString(claims) + ".synthetic"
				data, _ := json.Marshal(map[string]any{"tokens": map[string]string{"access_token": token, "refresh_token": "synthetic-refresh"}})
				return vm.PrivateSession{Files: map[string][]byte{capture[0]: data}}, nil
			}, nil
		},
	}
	choicetest.Choose(t, f.Data(), "", "codex", nil)
	a := api.New(api.Options{Data: f.Data(), Auth: f.Auth, Workspace: f.Workspace(), ToolLogin: service})
	// Use a TCP or in-memory HTTP connection through the same API dispatcher.
	client := basetest.ServeInMemory(t, a.Handler())
	entry := f.Auth.EntryLink("/")
	_, code, _ := strings.Cut(entry.URL, "#")
	cookie, csrf, ok, err := f.Auth.StartSession(code)
	if err != nil || !ok {
		t.Fatalf("start owner session: %v", err)
	}
	endpoint := strings.Replace(servertest.Origin, "http:", "ws:", 1) + api.Prefix + "/intelligences/cli-agents/codex/login"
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
	good, _, err := websocket.Dial(t.Context(), endpoint, options)
	if err != nil {
		t.Fatal(err)
	}
	defer good.CloseNow()
	first, _ := json.Marshal(map[string]string{"csrf": csrf})
	if err := good.Write(t.Context(), websocket.MessageText, first); err != nil {
		t.Fatal(err)
	}
	if kind, data, err := good.Read(t.Context()); err != nil || kind != websocket.MessageBinary ||
		string(data) != "https://example.test/login device-code" {
		t.Fatalf("login prompt: %d %q %v", kind, data, err)
	}
	if err := good.Write(t.Context(), websocket.MessageText, []byte("synthetic-answer\n")); err != nil {
		t.Fatal(err)
	}
	if kind, data, err := good.Read(t.Context()); err != nil || kind != websocket.MessageText || !strings.Contains(string(data), `"saved":true`) ||
		strings.Contains(string(data), "synthetic-refresh") {
		t.Fatalf("login result: %d %q %v", kind, data, err)
	}
	tool, _ := toollogin.Find("codex")
	if status := service.Status(tool); !status.Saved || status.AuthenticationFailed || called.Load() != 1 {
		t.Fatalf("login status: %#v (%d calls)", status, called.Load())
	}
}
