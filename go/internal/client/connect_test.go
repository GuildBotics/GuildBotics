package client

import (
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config/keychain"
	"guildbotics/go/internal/loopbackauth"
)

func TestALockedKeychainIsReportedAndOtherFailuresMeanNoCredential(t *testing.T) {
	for _, language := range []string{"en", "ja"} {
		_, err := consentClient(t.Context(), 1, language, func() (string, bool, error) { return "", false, keychain.ErrLocked })
		expected := base.T(language, "cli.server.keychain_locked")
		if err == nil || err.Error() != expected || strings.Contains(expected, "cli.server.") || expected == base.T(language, "cli.server.unreachable") {
			t.Fatalf("%s: %v", language, err)
		}
	}
	for _, read := range []func() (string, bool, error){
		func() (string, bool, error) { return "", false, keychain.ErrUnavailable },
		func() (string, bool, error) { return "", false, nil },
	} {
		if _, err := consentClient(t.Context(), 1, "en", read); err == nil || err.Error() != base.T("en", "cli.server.unreachable") {
			t.Fatal(err)
		}
	}
}

func TestTheMachineNameFitsTheConsentRules(t *testing.T) {
	for _, machine := range []string{"pc.local", "作業端末/DEV", strings.Repeat("a", 100)} {
		name := clientName(machine)
		if !loopbackauth.ValidClient(name) || !strings.HasPrefix(name, "GuildBotics CLI") {
			t.Errorf("%q", name)
		}
	}
	if name := clientName("作業端末/DEV.example"); name != "GuildBotics CLI -----DEV" {
		t.Errorf("%q", name)
	}
}

func TestCallbackStateAndConsentGateTheTokenExchange(t *testing.T) {
	var exchanged atomic.Int32
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/-/guildbotics/api/apps/token" || r.Method != http.MethodPost {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			return
		}
		exchanged.Add(1)
		var body map[string]string
		if err := json.UnmarshalRead(r.Body, &body); err != nil || !strings.HasSuffix(body["redirect_uri"], "/callback") ||
			len(body["code_verifier"]) != 64 || r.Header.Get("X-Guildbotics-Language") != "en" {
			t.Errorf("exchange %v %v", body, err)
		}
		switch body["code"] {
		case "refused-code":
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"message":"fixture refused"}`)
		case "runner-code":
			io.WriteString(w, `{"token":"bvt_`+strings.Repeat("0", 29)+`"}`)
		default:
			io.WriteString(w, `{"token":"gbt_0123456789abcdef_fixture"}`)
		}
	}))
	defer hub.Close()
	port := originPort(t, hub.URL)
	for _, tc := range []struct {
		code   *string
		runner string
		want   string
	}{
		{code: new("server-code"), want: "gbt_0123456789abcdef_fixture"},
		{want: base.T("en", "cli.server.denied")},
		{code: new("refused-code"), want: base.T("en", "cli.server.refused", "reason", "fixture refused")},
		{code: new("server-code"), runner: "device", want: base.T("en", "cli.server.refused", "reason", base.T("en", "cli.server.invalid_token"))},
		{code: new("runner-code"), runner: "device", want: "bvt_" + strings.Repeat("0", 29)},
	} {
		var printed strings.Builder
		answered := make(chan struct{})
		token, err := consent(t.Context(), port, "Fixture", "en", &printed, func(address string) {
			authorize, err := url.Parse(address)
			if err != nil || authorize.Path != "/authorize" {
				t.Fatalf("%q %v", address, err)
			}
			params := authorize.Query()
			if params.Get("code_challenge_method") != "S256" || params.Get("client") != "Fixture" || params.Get("runner") != tc.runner {
				t.Errorf("%v", params)
			}
			go func() {
				defer close(answered)
				get := func(query url.Values) int {
					res, err := http.Get(params.Get("redirect_uri") + "?" + query.Encode())
					if err != nil {
						t.Error(err)
						return 0
					}
					res.Body.Close()
					return res.StatusCode
				}
				if status := get(url.Values{"state": {"other"}, "code": {"forged"}}); status != http.StatusNotFound {
					t.Errorf("a callback of another state answered %d", status)
				}
				returned := url.Values{"state": {params.Get("state")}}
				if tc.code != nil {
					returned.Set("code", *tc.code)
				}
				if status := get(returned); status != http.StatusOK {
					t.Errorf("the callback answered %d", status)
				}
			}()
		}, tc.runner)
		<-answered
		if err != nil {
			token = err.Error()
		}
		if token != tc.want || !strings.Contains(printed.String(), "/authorize?") {
			t.Errorf("got %q, want %q; printed %q", token, tc.want, printed.String())
		}
	}
	if exchanged.Load() != 4 {
		t.Fatalf("exchanged %d codes", exchanged.Load())
	}
}
