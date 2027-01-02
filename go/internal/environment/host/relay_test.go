package host

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func relayRequestForTest(t *testing.T, g *Gateway, method, path, standIn string, body io.Reader) *http.Request {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), method, strings.Replace(g.URL(), "host.microsandbox.internal", "127.0.0.1", 1)+path, body)
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+standIn)
	return r
}

func TestGatewayAuthenticatesBeforeLookingUpThePinnedUpstream(t *testing.T) {
	t.Parallel()
	var lookedUp atomic.Int32
	g, err := OpenGateway(Policy{Origin: "http://127.0.0.1", Routes: []Route{{"POST", "/allowed"}}},
		func(context.Context, string) (string, error) {
			lookedUp.Add(1)
			return "synthetic", nil
		}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { g.Close() })
	previous := g.Lend("previous")
	current := g.Lend("current")
	status := func(method, path, token string) int {
		t.Helper()
		answer, err := http.DefaultClient.Do(relayRequestForTest(t, g, method, path, token, nil))
		if err != nil {
			t.Fatal(err)
		}
		answer.Body.Close()
		return answer.StatusCode
	}
	if got := status("POST", "/allowed", previous.StandIn); got != 401 {
		t.Errorf("the replaced token returned %d", got)
	}
	// The end of the replaced lease leaves the current one.
	previous.Release()
	for _, check := range []struct {
		method, path, token string
		want                int
	}{
		{"POST", "/allowed", "invalid", 401},
		{"GET", "/allowed", current.StandIn, 403},
		{"POST", "//allowed", current.StandIn, 403},
		{"POST", "/x/../allowed", current.StandIn, 403},
		{"POST", "/allowed/extra", current.StandIn, 403},
	} {
		if got := status(check.method, check.path, check.token); got != check.want {
			t.Errorf("%s %s returned %d, want %d", check.method, check.path, got, check.want)
		}
	}
	if lookedUp.Load() != 0 {
		t.Fatalf("looked up a credential %d times", lookedUp.Load())
	}
}

func TestTLSGatewayRetriesTheSameRequestAndMasksTheStream(t *testing.T) {
	t.Parallel()
	calls := make(chan string, 3)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(r.Body)
		if err != nil || r.URL.RequestURI() != "/inference?stream=true" || string(data) != "same request body" ||
			r.Header.Get("X-Api-Key") != "" || r.Header.Get("X-Connection-Only") != "" ||
			r.Header.Get("Upgrade") != "" {
			t.Error("unexpected request at the upstream")
		}
		token := r.Header.Get("Authorization")
		if token == "Bearer first-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if token != "Bearer second-token" {
			t.Error("wrong token in the retried request")
		}
		w.Header().Set("X-Echo", "first-token second-token")
		w.Header().Set("Connection", "x-private")
		w.Header().Set("X-Private", "removed")
		fmt.Fprint(w, "prefix second-")
		_ = http.NewResponseController(w).Flush()
		fmt.Fprint(w, "token suffix")
	}))
	t.Cleanup(upstream.Close)
	policy := Policy{Origin: upstream.URL, Routes: []Route{{"POST", "/inference"}}}
	g, err := OpenGateway(policy, func(_ context.Context, rejected string) (string, error) {
		calls <- rejected
		if rejected == "" {
			return "first-token", nil
		}
		return "second-token", nil
	}, []string{"127.0.0.1", "host.microsandbox.internal"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { g.Close() })
	g.Lend("stand-in")
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(g.CA) {
		t.Fatal("invalid gateway CA")
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport}
	req := relayRequestForTest(t, g, "POST", "/inference?stream=true", "stand-in", strings.NewReader("same request body"))
	req.Header.Set("X-Api-Key", "guest-only")
	req.Header.Set("Connection", "Upgrade, X-Connection-Only")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("X-Connection-Only", "guest-only")
	answer, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer answer.Body.Close()
	data, err := io.ReadAll(answer.Body)
	if err != nil || answer.StatusCode != 200 || string(data) != "prefix ************ suffix" ||
		answer.Header.Get("X-Echo") != "*********** ************" || answer.Header.Get("X-Private") != "" {
		t.Errorf("unexpected masked response: %d %q %v", answer.StatusCode, data, err)
	}
	if len(calls) != 2 || <-calls != "" || <-calls != "first-token" {
		t.Fatal("credential lookup did not receive the rejected token exactly once")
	}
}

func TestGatewayRevocationStopsAnUpstreamStreamBeforeItsNextChunk(t *testing.T) {
	t.Parallel()
	cancelled := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "chunk")
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
		close(cancelled)
	}))
	t.Cleanup(upstream.Close)
	g, err := OpenGateway(Policy{Origin: upstream.URL, Routes: []Route{{"GET", "/stream"}}},
		func(context.Context, string) (string, error) { return "token-from-host", nil },
		nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { g.Close() })
	lease := g.Lend("stand-in")
	answer, err := http.DefaultClient.Do(relayRequestForTest(t, g, "GET", "/stream", lease.StandIn, nil))
	if err != nil {
		t.Fatal(err)
	}
	defer answer.Body.Close()
	first := make([]byte, 5)
	if _, err := io.ReadFull(answer.Body, first); err != nil || string(first) != "chunk" {
		t.Fatalf("first chunk: %q %v", first, err)
	}
	lease.Release()
	if rest, err := io.ReadAll(answer.Body); err != nil || len(rest) != 0 {
		t.Errorf("revoked stream: %q %v", rest, err)
	}
	<-cancelled
}

func TestGatewayStopsAfterTwoUnauthorizedAnswersAndNeverFollowsRedirects(t *testing.T) {
	var logged bytes.Buffer
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	for _, test := range []struct {
		name   string
		status int
		want   int
	}{
		{"unauthorized", http.StatusUnauthorized, http.StatusUnauthorized},
		{"redirect", http.StatusTemporaryRedirect, http.StatusTemporaryRedirect},
		{"encoded", http.StatusOK, http.StatusBadGateway},
		{"upgrade", http.StatusSwitchingProtocols, http.StatusBadGateway},
	} {
		t.Run(test.name, func(t *testing.T) {
			var called atomic.Int32
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called.Add(1)
				if r.URL.Path != "/allowed" {
					t.Error("gateway followed an upstream redirect")
				}
				w.Header().Set("Location", "/private")
				if test.name == "encoded" {
					w.Header().Set("Content-Encoding", "gzip")
				}
				w.WriteHeader(test.status)
			}))
			t.Cleanup(provider.Close)
			refused := make(chan string, 3)
			gateway, err := OpenGateway(Policy{Origin: provider.URL, Routes: []Route{{"POST", "/allowed"}}},
				func(_ context.Context, rejected string) (string, error) {
					refused <- rejected
					if rejected == "fresh" {
						return "", LoginRefusal("有効なログインが必要です。")
					}
					if rejected == "old" {
						return "fresh", nil
					}
					return "old", nil
				}, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { gateway.Close() })
			gateway.Lend("guest-token")
			client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
			res, err := client.Do(relayRequestForTest(t, gateway, "POST", "/allowed", "guest-token", strings.NewReader("payload")))
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			body, err := io.ReadAll(res.Body)
			if err != nil || res.StatusCode != test.want {
				t.Fatalf("response %d: %q %v", res.StatusCode, body, err)
			}
			if test.name == "encoded" && !strings.Contains(logged.String(), "encoded response") {
				t.Error(logged.String())
			}
			if test.status == http.StatusUnauthorized {
				if called.Load() != 2 || len(refused) != 3 || <-refused != "" || <-refused != "old" || <-refused != "fresh" ||
					!strings.Contains(string(body), "有効なログインが必要です。") {
					t.Fatalf("401 did not report both refusals: %s, %d requests", body, called.Load())
				}
			} else if called.Load() != 1 {
				t.Fatalf("%d upstream requests", called.Load())
			}
		})
	}
}

func TestGatewayReportsARefusedPathOncePerLeaseWithoutRequestData(t *testing.T) {
	t.Parallel()
	var routes []Route
	g, err := OpenGateway(Policy{}, func(context.Context, string) (string, error) {
		t.Error("looked up a credential for a refused path")
		return "", nil
	}, nil, func(route Route) { routes = append(routes, route) })
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	for _, token := range []string{"turn-one", "turn-two"} {
		g.Lend(token)
		for range 2 {
			req := relayRequestForTest(t, g, "POST", "/not-allowed?hidden=synthetic-query", token, strings.NewReader("synthetic-body"))
			req.Header.Set("X-Synthetic", "synthetic-header")
			answer, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			answer.Body.Close()
			if answer.StatusCode != 403 {
				t.Fatalf("a refused path returned %d", answer.StatusCode)
			}
		}
	}
	want := Route{"POST", "/not-allowed"}
	if len(routes) != 2 || routes[0] != want || routes[1] != want {
		t.Fatal("unsafe or duplicate route diagnostics")
	}
}

func TestTLSGatewayTrustsOnlyItsOwnCAAndNames(t *testing.T) {
	t.Parallel()
	source := func(context.Context, string) (string, error) { return "", nil }
	var gateways [2]*Gateway
	for i := range gateways {
		var err error
		gateways[i], err = OpenGateway(Policy{}, source, []string{"127.0.0.1"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer gateways[i].Close()
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(gateways[0].CA)
	for _, test := range []struct {
		gateway *Gateway
		name    string
		ca      *x509.CertPool
		ok      bool
	}{
		{gateways[0], "127.0.0.1", pool, true},
		{gateways[0], "other.test", pool, false},
		{gateways[0], "127.0.0.1", x509.NewCertPool(), false},
		{gateways[1], "127.0.0.1", pool, false},
	} {
		client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: test.ca, ServerName: test.name}}}
		answer, err := client.Do(relayRequestForTest(t, test.gateway, "GET", "/probe", "not-lent", nil))
		if (err == nil) != test.ok {
			t.Fatalf("trust %s: %v", test.name, err)
		}
		if err == nil {
			answer.Body.Close()
			if answer.StatusCode != 401 {
				t.Fatalf("the CA admitted a request without a lease: %d", answer.StatusCode)
			}
		}
		client.CloseIdleConnections()
	}
}

func TestEverySDKHeaderReachesOnlyItsPinnedUpstreamAndMasksEchoes(t *testing.T) {
	t.Parallel()
	for _, provider := range []Provider{OpenAI, Anthropic, Gemini} {
		t.Run(provider.CredentialHeader(), func(t *testing.T) {
			correct := provider.CredentialHeader()
			real := "synthetic-real"
			want := real
			if correct == "Authorization" {
				want = "Bearer " + want
			}
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				for _, name := range []string{"Authorization", "X-Goog-Api-Key", "X-Api-Key"} {
					if name != correct && r.Header.Get(name) != "" || name == correct && r.Header.Get(name) != want {
						t.Errorf("incorrect credential header: %s", name)
					}
				}
				w.Header().Set("X-Echo", want)
				fmt.Fprint(w, want)
			}))
			defer remote.Close()
			policy := Policy{Provider: provider, Origin: remote.URL, Routes: []Route{{"POST", "/sdk"}}}
			g, err := OpenGateway(policy, func(context.Context, string) (string, error) { return real, nil }, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer g.Close()
			g.Lend("guest")
			req := relayRequestForTest(t, g, "POST", "/sdk", "guest", nil)
			req.Host = "other.test"
			req.Header.Set("X-Goog-Api-Key", "guest")
			req.Header.Set("X-Api-Key", "guest")
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			payload, err := io.ReadAll(res.Body)
			if err != nil || res.StatusCode != 200 || strings.Contains(string(payload), real) || strings.Contains(res.Header.Get("X-Echo"), real) {
				t.Fatalf("gateway did not redact a provider response: %d %v", res.StatusCode, err)
			}
		})
	}
}

// A relayed request carries the guest's User-Agent, or none: never Go's.
func TestGatewayRelaysOnlyTheGuestsUserAgent(t *testing.T) {
	t.Parallel()
	received := make(chan http.Header, 1)
	provider := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		received <- r.Header
	}))
	t.Cleanup(provider.Close)
	g, err := OpenGateway(Policy{Origin: provider.URL, Routes: []Route{{"POST", "/allowed"}}},
		func(context.Context, string) (string, error) { return "synthetic", nil }, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { g.Close() })
	g.Lend("guest")
	for _, supplied := range []string{"", "guest-cli/1.0"} {
		request := relayRequestForTest(t, g, "POST", "/allowed", "guest", nil)
		request.Header.Set("User-Agent", supplied) // empty: Go sends none
		answer, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		answer.Body.Close()
		if answer.StatusCode != 200 {
			t.Fatalf("supplied %q: %d", supplied, answer.StatusCode)
		}
		got := <-received
		if agent := got.Get("User-Agent"); agent != supplied || got.Get("Accept-Encoding") != "identity" {
			t.Errorf("supplied %q, relayed %v", supplied, got)
		}
	}
}
