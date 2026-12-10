package host

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"io"
	"net/http"
	"strconv"
	"testing"
)

func TestHostCallsRequireTheCommandTokenAndPreserveTheWireEnvelope(t *testing.T) {
	t.Parallel()
	window, err := OpenWindow(func(_ context.Context, call string, args jsontext.Value) (any, *CallError) {
		if call == "record" {
			return args, nil
		}
		return nil, Refused("unknown call")
	})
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
