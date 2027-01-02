package host

import (
	"net/http"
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
