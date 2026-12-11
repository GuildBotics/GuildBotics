package host

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestProvidersStripEveryCredentialButKeepTheQueryAndBetaHeader(t *testing.T) {
	t.Parallel()
	for _, provider := range []Provider{OpenAI, Anthropic, Gemini, Jev} {
		policy := Policy{Provider: provider, Origin: "https://example.test",
			Routes: []Route{{"POST", "/v1/messages"}}}
		if target, ok := policy.Target("POST", "/v1/messages?beta=true"); target != "https://example.test/v1/messages?beta=true" || !ok {
			t.Errorf("%v: target %q %v", provider, target, ok)
		}
		for _, path := range []string{"/v1/messages-evil", "/v1/messages/subroute", "//evil/v1/messages",
			"/v1/messages/../admin", "/v1/messages%2fadmin"} {
			if target, ok := policy.Target("POST", path); ok {
				t.Errorf("%v: %s went to %s", provider, path, target)
			}
		}
		if _, ok := policy.Target("GET", "/v1/messages"); ok {
			t.Errorf("%v: GET was relayed", provider)
		}
		headers := policy.Headers(http.Header{
			"Authorization": {"guest"}, "x-api-key": {"guest"}, "x-goog-api-key": {"guest"},
			"anthropic-beta": {"beta"}, "Connection": {"x-extra"}, "x-extra": {"hop"},
		}, "synthetic")
		if headers.Get("Anthropic-Beta") != "beta" || headers.Get("X-Extra") != "" {
			t.Errorf("%v: headers %v", provider, headers)
		}
		for _, values := range headers {
			if slices.Contains(values, "guest") {
				t.Errorf("%v: a guest credential was kept: %v", provider, headers)
			}
		}
		if headers.Get(provider.CredentialHeader()) == "" || headers.Get("Accept-Encoding") != "identity" {
			t.Errorf("%v: headers %v", provider, headers)
		}
	}
}

func TestReplacementAndRevocationEndEarlierLeases(t *testing.T) {
	t.Parallel()
	var leases Leases
	first := leases.Lend()
	second := leases.Lend()
	if first.Active() {
		t.Error("the replaced lease is active")
	}
	first.Release()
	if !second.Active() {
		t.Error("releasing the replaced lease ended its replacement")
	}
	if generation, ok := leases.Authorize(second.StandIn); !ok || generation != second.Generation {
		t.Errorf("authorize %d %v", generation, ok)
	}
	leases.Revoke()
	if second.Active() {
		t.Error("the revoked lease is active")
	}
}

func TestEchoesAreMaskedAtEveryChunkBoundary(t *testing.T) {
	t.Parallel()
	text := []byte("a synthetic-token z")
	for split := range len(text) + 1 {
		mask := NewMask("synthetic-token")
		actual := append(mask.Feed(text[:split], false), mask.Feed(text[split:], true)...)
		if string(actual) != "a *************** z" {
			t.Errorf("split %d: %q", split, actual)
		}
	}
}

func TestWildcardRoutesStayUnderTheirPrefixAndExplicitOriginsArePinned(t *testing.T) {
	t.Parallel()
	policy := Policy{Provider: OpenAI, Origin: "https://primary.example",
		Routes: []Route{{"POST", "/agents/*"}, {"GET", "https://profile.example/me"}}}
	for _, c := range []struct{ method, path, want string }{
		{"POST", "/agents/owner/repo?x=1", "https://primary.example/agents/owner/repo?x=1"},
		{"GET", "/me", "https://profile.example/me"},
	} {
		if target, ok := policy.Target(c.method, c.path); target != c.want || !ok {
			t.Errorf("%s %s: %q %v", c.method, c.path, target, ok)
		}
	}
	for _, path := range []string{"/agents", "/agents/", "/agents//repo", "/agents/../admin",
		"/agents/%2e%2e/admin", "/agents/owner/../../admin"} {
		if target, ok := policy.Target("POST", path); ok {
			t.Errorf("%s went to %s", path, target)
		}
	}
}

// A relayed request carries the guest's User-Agent, or none: never Go's.
func TestRelayedHeadersAddNoUserAgent(t *testing.T) {
	t.Parallel()
	received := make(chan http.Header, 2)
	provider := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		received <- r.Header
	}))
	defer provider.Close()
	policy := Policy{Provider: Anthropic, Origin: provider.URL, Routes: []Route{{"POST", "/v1/messages"}}}
	client := &http.Client{Transport: &http.Transport{}}
	for _, supplied := range []string{"", "guest-cli/1.0"} {
		guest := http.Header{}
		if supplied != "" {
			guest.Set("User-Agent", supplied)
		}
		target, _ := policy.Target("POST", "/v1/messages")
		request, err := http.NewRequest("POST", target, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header = policy.Headers(guest, "synthetic")
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		got := <-received
		if agent := got.Get("User-Agent"); agent != supplied {
			t.Errorf("supplied %q, relayed %q", supplied, agent)
		}
		if got.Get("X-Api-Key") != "synthetic" || got.Get("Accept-Encoding") != "identity" {
			t.Errorf("relayed %v", got)
		}
	}
}
