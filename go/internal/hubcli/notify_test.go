package hubcli

import (
	"bytes"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/branvilvault"
)

// A notice of the updater reaches the webhook without the Hub, which keeps it
// once it runs without sending it again.
func TestHubNotifyReachesTheOwnerWithAndWithoutTheHub(t *testing.T) {
	w := branviltest.NewWorld(t, nil)
	target, err := url.Parse(w.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	// Whether the Hub's answers are lost on the way back.
	var lost atomic.Bool
	p := newCLIPeer(t, func(out http.ResponseWriter, r *http.Request) {
		r.Header.Set("Authorization", "Bearer "+w.Owner)
		if lost.Load() {
			proxy.ServeHTTP(httptest.NewRecorder(), r)
			panic(http.ErrAbortHandler)
		}
		proxy.ServeHTTP(out, r)
	})
	identity := t.TempDir()
	t.Setenv(base.HomeEnv, filepath.Dir(p.data))
	t.Setenv(base.IdentityRootEnv, identity)
	t.Setenv(protocol.PortEnv, p.env.Vars[protocol.PortEnv])
	t.Setenv("GUILDBOTICS_CODE_HOST_DATA_DIR", w.Data)

	var calls atomic.Int32
	hook := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer hook.Close()
	keys := &relocationKeys{}
	vault := branvilvault.New(identity, filepath.Dir(p.data), keys)
	if err := vault.Set(branvil.NewSecrets(vault, w.Data).Webhook(), hook.URL); err != nil {
		t.Fatal(err)
	}
	w.Want(200, "PUT", "/admin/webhook", w.Owner, map[string]any{"url": hook.URL})

	notify := func(key string, sent bool) (hubNotifyResult, error) {
		t.Helper()
		var out bytes.Buffer
		entry := cliEntry{language: "en", stdin: strings.NewReader("Updates stopped\nDisk is full."), stdout: &out,
			keys: func(string, string) config.Keychain { return keys }}
		var result hubNotifyResult
		if err := entry.hubNotify(t.Context(), key, sent); err != nil {
			return result, err
		}
		return result, json.Unmarshal(out.Bytes(), &result)
	}
	unseen := func(want float64) {
		t.Helper()
		if got := w.OK("/workspaces/acme/notices/unseen", w.Owner).N("count"); got != want {
			t.Errorf("%v unseen, want %v", got, want)
		}
	}

	p.release()
	if result, err := notify("down", false); err != nil || result.Stored || calls.Load() != 1 {
		t.Fatalf("without the Hub: %+v %v, %d sent", result, err, calls.Load())
	}
	if _, err := notify("down", true); err == nil {
		t.Error("a stopped Hub kept a notice")
	}
	unseen(0)

	port, err := strconv.Atoi(p.env.Vars[protocol.PortEnv])
	if err != nil {
		t.Fatal(err)
	}
	lock, err := protocol.HoldLock(p.data, port, "en")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	for range 2 {
		if result, err := notify("down", true); err != nil || !result.Stored || calls.Load() != 1 {
			t.Fatalf("with the Hub again: %+v %v, %d sent", result, err, calls.Load())
		}
	}
	unseen(1)
	if result, err := notify("up", false); err != nil || !result.Stored || calls.Load() != 2 {
		t.Fatalf("with the Hub: %+v %v, %d sent", result, err, calls.Load())
	}
	unseen(2)

	// The Hub sent the notice, though the updater cannot tell and asks again.
	lost.Store(true)
	if result, err := notify("lost answer", false); err == nil || calls.Load() != 3 {
		t.Fatalf("without the Hub's answer: %+v %v, %d sent", result, err, calls.Load())
	}
	lost.Store(false)
	if result, err := notify("lost answer", false); err != nil || !result.Stored || calls.Load() != 3 {
		t.Fatalf("asked again: %+v %v, %d sent", result, err, calls.Load())
	}
	unseen(3)
}
