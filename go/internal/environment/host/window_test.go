package host

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestHostCallsRequireTheCommandTokenAndPreserveTheWireEnvelope(t *testing.T) {
	t.Parallel()
	window, err := OpenWindow(func(_ context.Context, call string, args jsontext.Value) (any, *CallError) {
		if call == "record" {
			return args, nil
		}
		return nil, Refused("unknown call")
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer window.Close()
	client := &http.Client{Transport: &http.Transport{}}
	post := func(call, token, host string) (int, string) {
		request, err := http.NewRequest("POST",
			"http://127.0.0.1:"+strconv.Itoa(int(window.Guest().Port))+"/host/"+call,
			bytes.NewReader([]byte(`{"entries":[]}`)))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		if host != "" {
			request.Host = host
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(response.Body)
		return response.StatusCode, string(body)
	}
	token := window.Guest().Token
	if status, _ := post("record", "", ""); status != http.StatusUnauthorized {
		t.Errorf("without the token: %d", status)
	}
	if status, body := post("record", token, ""); status != http.StatusOK || body != `{"result":{"entries":[]}}` {
		t.Errorf("a call: %d %s", status, body)
	}
	if status, _ := post("record", token, "evil.test"); status != http.StatusUnauthorized {
		t.Errorf("another host: %d", status)
	}
	if status, body := post("unknown", token, "host.microsandbox.internal:1"); status != http.StatusForbidden ||
		body != `{"error":{"category":"refused","message":"unknown call","details":{}}}` {
		t.Errorf("an unknown call: %d %s", status, body)
	}
}

func TestMCPOnlyDispatchesMemberCallsWithTheCommandTokenAndCurrentGrant(t *testing.T) {
	t.Parallel()
	called := make(chan MemberRequest, 1)
	broker := NewNativeBroker(t.Context(), Invocation{PersonID: "fixture"}, func(_ context.Context, arguments []string, stdin string, _ Invocation) MemberResult {
		called <- MemberRequest{Arguments: arguments, Stdin: stdin}
		return MemberResult{Stdout: "fixture answer"}
	}, nil)
	defer broker.Close()
	w, err := OpenWindow(func(context.Context, string, jsontext.Value) (any, *CallError) { return nil, nil }, broker)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.Close() })
	url := "http://127.0.0.1:" + strconv.Itoa(int(w.Guest().Port)) + "/mcp"
	post := func(raw, token, host string) (int, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, strings.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		return res.StatusCode, string(body)
	}
	token := "Bearer " + w.Guest().Token
	if code, _ := post(`{"method":"initialize"}`, "", ""); code != 401 {
		t.Fatalf("anonymous initialization: %d", code)
	}
	if code, _ := post(`{"method":"initialize"}`, token, "other.test"); code != 401 {
		t.Fatalf("foreign Host: %d", code)
	}
	if code, body := post(`{"method":"initialize","id":7}`, token, ""); code != 200 || !strings.Contains(body, "2025-03-26") {
		t.Fatalf("initialization: %d %s", code, body)
	}
	grant := broker.Activate()
	call := `{"method":"tools/call","id":"x","params":{"name":"guildbotics_member","arguments":{"arguments":["context","--person","fixture"],"stdin":"literal","turn_grant":"` + grant + `"}}}`
	if code, body := post(call, token, ""); code != 200 || !strings.Contains(body, "fixture answer") {
		t.Fatalf("member call: %d %s", code, body)
	}
	if got := <-called; got.Stdin != "literal" || len(got.Arguments) != 3 {
		t.Fatalf("broker arguments: %#v", got)
	}
	broker.Deactivate()
	if code, body := post(call, token, ""); code != 200 || strings.Contains(body, "fixture answer") || len(called) != 0 {
		t.Fatalf("revoked call: %d %s", code, body)
	}
}

// Closing the window closes its connections at once, one that never sent a
// call included, and returns once the call it is answering has settled.
func TestClosingTheWindowWaitsForItsCallsButNotForIdleConnections(t *testing.T) {
	t.Parallel()
	entered, release := make(chan struct{}), make(chan struct{})
	var settled atomic.Bool
	window, err := OpenWindow(func(ctx context.Context, _ string, _ jsontext.Value) (any, *CallError) {
		close(entered)
		<-release
		settled.Store(ctx.Err() == nil)
		return nil, nil
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	address := "127.0.0.1:" + strconv.Itoa(int(window.Guest().Port))
	silent, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	go func() {
		request, _ := http.NewRequest("POST", "http://"+address+"/host/record", strings.NewReader(`{}`))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+window.Guest().Token)
		if response, err := (&http.Client{Transport: &http.Transport{}}).Do(request); err == nil {
			response.Body.Close()
		}
	}()
	<-entered
	closed := make(chan error, 1)
	go func() { closed <- window.Close() }()
	// http.Server.Shutdown would hold a connection without a call for 5 s.
	if err := silent.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := silent.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("the idle connection was not closed: %v", err)
	}
	select {
	case err := <-closed:
		t.Fatalf("closed while answering a call: %v", err)
	default:
	}
	close(release)
	if err := <-closed; err != nil || !settled.Load() {
		t.Fatalf("close %v, the call settled %v", err, settled.Load())
	}
}
