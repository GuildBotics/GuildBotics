package branvil_test

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
)

func TestHubOriginIsBoundToItsLocalServer(t *testing.T) {
	t.Parallel()
	const hub = "http://127.0.0.1:7878"
	for _, origin := range []string{hub + "/git/acme/demo.git", hub + "/git/acme/demo"} {
		if got, err := branvil.HubRepository(origin, hub); err != nil || got != "acme/demo" {
			t.Errorf("%s: %s, %v", origin, got, err)
		}
	}
	for _, origin := range []string{"https://127.0.0.1:7878/git/acme/demo", "http://127.0.0.1:7879/git/acme/demo",
		"http://member@127.0.0.1:7878/git/acme/demo", hub + "/git/acme/demo?q", hub + "/git/acme/demo#",
		hub + "/git/acme", hub + "/git/acme/%2f", hub + "/workspaces/acme/repos/demo"} {
		if got, err := branvil.HubRepository(origin, hub); err == nil {
			t.Errorf("accepted %s as %s", origin, got)
		}
	}
}

func TestHubReadsOnlyItsLocalServerAndOmitsRemoteErrorBodies(t *testing.T) {
	t.Parallel()
	one, two := strings.Repeat("1", 40), strings.Repeat("2", 40)
	broken := strings.Repeat("3", 40)
	const credential = "owner-fixture"
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+credential {
			t.Error("local request did not authenticate")
			w.WriteHeader(401)
			return
		}
		if !strings.HasPrefix(r.URL.EscapedPath(), "/api/v1/repos/acme%2Fdemo/") {
			t.Errorf("wrong repository path: %s", r.URL.EscapedPath())
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/releases") && r.URL.Query().Get("since") == broken:
			_, _ = w.Write([]byte(`{"since_on_main":"fixture-private-value"}`))
		case strings.HasSuffix(r.URL.Path, "/releases"):
			fmt.Fprintf(w, `{"releases":[{"name":"v1","sha":%q}],"since_on_main":true}`, one)
		case strings.HasSuffix(r.URL.Path, "/verification/commits") && r.URL.Query().Get("cursor") == "":
			fmt.Fprintf(w, `{"items":[{"sha":%q,"mark":"failed"}],"next_cursor":"next page"}`, two)
		case strings.HasSuffix(r.URL.Path, "/verification/commits") && r.URL.Query().Get("cursor") == "next page":
			fmt.Fprintf(w, `{"items":[{"sha":%q,"mark":"verified"}],"next_cursor":null}`, one)
		case strings.HasSuffix(r.URL.Path, "/artifacts/fail"):
			http.Error(w, "fixture-error-body", http.StatusServiceUnavailable)
		default:
			w.WriteHeader(404)
		}
	}))
	defer s.Close()
	origin := s.URL + "/git/acme/demo.git"
	got, err := branvil.HubReleases(t.Context(), s.URL, credential, "", origin, two)
	if err != nil || !got.SinceOnMain || len(got.Releases) != 1 || got.Releases[0].SHA != one {
		t.Fatalf("releases: %+v, %v", got, err)
	}
	if _, err := branvil.HubReleases(t.Context(), s.URL, credential, "", origin, broken); err == nil ||
		!strings.Contains(err.Error(), "/releases") || !strings.Contains(err.Error(), "bool") ||
		strings.Contains(err.Error(), "fixture-private-value") {
		t.Errorf("invalid releases response: %v", err)
	}
	if err := branvil.HubRequireVerified(t.Context(), s.URL, credential, origin, one); err != nil {
		t.Error(err)
	}
	if err := branvil.HubRequireVerified(t.Context(), s.URL, credential, origin, two); err == nil {
		t.Error("accepted failed verification")
	}
	if _, err := branvil.HubArtifact(t.Context(), s.URL, credential, origin, one, "fail"); err == nil ||
		strings.Contains(err.Error(), "fixture-error-body") || strings.Contains(err.Error(), credential) {
		t.Errorf("unsafe artifact error: %v", err)
	}
}

func TestWebhookIsVaultScopedAndMasksDeliveryErrors(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	received := make(chan string, 1)
	s := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		received <- body["text"]
		http.Error(rw, "fixture-error-body", 500)
	}))
	defer s.Close()
	path := "/admin/webhook"
	target := s.URL + "/fixture-credential"
	w.Want(403, "PUT", path, w.Mira, map[string]any{"url": target})
	view := w.Want(200, "PUT", path, w.Owner, map[string]any{"url": target})
	if !view.B("set") || view.S("host") != "127.0.0.1" || strings.Contains(view.String(), "fixture-credential") {
		t.Fatalf("webhook view: %s", view.String())
	}
	if sent, err := branvil.HubNotify(t.Context(), w.Vault, w.Data, "notice"); sent || err == nil || err.Error() != "the webhook answered 500 Internal Server Error" {
		t.Fatalf("webhook status: %v, %v", sent, err)
	}
	if got := <-received; got != "notice" {
		t.Errorf("payload: %q", got)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	unavailable := "http://" + ln.Addr().String() + "/fixture-credential"
	ln.Close()
	w.Want(200, "PUT", path, w.Owner, map[string]any{"url": unavailable})
	if _, err := w.Service.SendWebhook(t.Context(), "notice"); err == nil || err.Error() != "could not connect to the webhook" {
		t.Errorf("connect: %v", err)
	}
	if view := w.Want(200, "DELETE", path, w.Owner, nil); view.B("set") {
		t.Error("the webhook stayed configured")
	}
}

func TestReleaseCheckRetriesOnlyTransientFailures(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		status, failures, calls int
		success                 bool
	}{
		{"recovers", 503, 2, 3, true},
		{"unreachable", 0, 4, 4, false},
		{"unauthorized", 401, 1, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if int(calls.Add(1)) <= tc.failures {
					if tc.status == 0 {
						panic(http.ErrAbortHandler)
					}
					w.WriteHeader(tc.status)
					return
				}
				fmt.Fprint(w, `{"since_on_main":true,"releases":[]}`)
			}))
			defer server.Close()
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				releases, err := branvil.HubReleases(t.Context(), server.URL, "fixture", "acme/demo", "", strings.Repeat("1", 40))
				if (err == nil) != tc.success || releases.SinceOnMain != tc.success || int(calls.Load()) != tc.calls ||
					time.Since(start) != time.Duration(tc.calls-1)*10*time.Second {
					t.Fatalf("calls=%d elapsed=%v releases=%+v err=%v", calls.Load(), time.Since(start), releases, err)
				}
			})
		})
	}
}
