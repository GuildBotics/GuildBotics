package auth

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestForwardRequestBoundary(t *testing.T) {
	a := open(t, t.TempDir(), time.Now)
	handler := a.forward("8765", "/apply")
	key := publicKey(1)
	for _, tc := range []struct {
		method, path, header, origin, body string
		status                             int
	}{
		{"POST", "/keys", "", "", key, 403},
		{"POST", "/apply", "0", "", key + " join laptop", 403},
		{"POST", "/keys", "1", "https://example.test", key, 403},
		{"GET", "/keys", "1", "", key, 403},
		{"POST", "/keys?x=y", "1", "", key, 403},
		{"POST", "/keys", "1", "", "invalid", 400},
		{"POST", "/keys", "1", "", key + " extra", 400},
		{"POST", "/apply", "1", "", key + " shell", 400},
		{"POST", "/apply", "1", "", key + " join bad;name", 403},
		{"POST", "/apply", "1", "", key + " join ", 403},
		{"POST", "/apply", "1", "", key + " join " + strings.Repeat("a", 129), 403},
		{"POST", "/apply", "1", "", key + " join " + strings.Repeat("a", 150), 400},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		if tc.header != "" {
			req.Header.Set("X-GuildBotics-SSH", tc.header)
		}
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		w := httptest.NewRecorder()
		// Cancel an accidentally admitted join instead of waiting for approval.
		ctx, cancel := context.WithCancel(req.Context())
		cancel()
		handler.ServeHTTP(w, req.WithContext(ctx))
		if w.Code != tc.status || w.Body.Len() != 0 {
			t.Errorf("%s %s: got %d, want %d and no body", tc.method, tc.path, w.Code, tc.status)
		}
	}
}

func TestForwardEnrollment(t *testing.T) {
	c := newClock()
	a := open(t, t.TempDir(), c.Now)
	server := httptest.NewServer(a.forward("8765", "/apply"))
	t.Cleanup(server.Close)
	client := server.Client()
	client.Timeout = 5 * time.Second
	key := publicKey(2)
	_, code, _ := KeyIdentity(key)
	post := func(path, body string) *bufio.Scanner {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), "POST", server.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-GuildBotics-SSH", "1")
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { res.Body.Close() })
		if res.StatusCode != 200 {
			t.Fatal(path, res.StatusCode)
		}
		return bufio.NewScanner(res.Body)
	}
	line := func(s *bufio.Scanner, want string) {
		t.Helper()
		if !s.Scan() || s.Text() != want {
			t.Fatalf("unexpected response line: %v", s.Err())
		}
	}
	end := func(s *bufio.Scanner) {
		t.Helper()
		if s.Scan() || s.Err() != nil {
			t.Fatalf("expected clean EOF: %v", s.Err())
		}
	}
	suffix := `,command="/apply ` + key + `" ssh-ed25519 ` + key
	keys := func(options string) {
		t.Helper()
		s := post("/keys", key)
		if options != "" {
			line(s, options+suffix)
		}
		end(s)
	}
	keys("restrict")
	for _, decision := range []string{"reject", "expire", "approve"} {
		s := post("/apply", key+" join laptop")
		line(s, code)
		_, pending := a.Machines()
		if len(pending) != 1 || pending[0].Code != code || pending[0].Name != "laptop" {
			t.Fatal("missing application")
		}
		switch decision {
		case "reject":
			if err := a.Decide(code, nil); err != nil {
				t.Fatal(err)
			}
		case "expire":
			c.Advance(approvalLifetime)
			if a.Decide(code, []Role{Member}) == nil {
				t.Fatal("expired application approved")
			}
		case "approve":
			if err := a.Decide(code, []Role{Member}); err != nil {
				t.Fatal(err)
			}
			if !s.Scan() {
				t.Fatal("missing grant")
			}
			grant := s.Text()
			if _, _, err := a.Redeem(grant); err != nil {
				t.Fatal(err)
			}
			if _, _, err := a.Redeem(grant); err == nil {
				t.Fatal("grant replay")
			}
		}
		end(s)
		if decision != "approve" {
			keys("restrict")
		}
	}
	watch := func() (*bufio.Scanner, string) {
		t.Helper()
		s := post("/keys", key)
		prefix := `restrict,port-forwarding,permitopen="127.0.0.1:8765"` + suffix + " "
		if !s.Scan() || !strings.HasPrefix(s.Text(), prefix) || len(s.Text()) != len(prefix)+64 {
			t.Fatal("missing session identity")
		}
		body := key + " " + strings.TrimPrefix(s.Text(), prefix)
		end(s)
		w := post("/watch", body)
		line(w, "active")
		return w, body
	}
	old, body := watch()
	join := post("/apply", key+" join laptop")
	line(join, code)
	if err := a.Decide(code, []Role{Runner}); err != nil {
		t.Fatal(err)
	}
	if !join.Scan() {
		t.Fatal("missing new grant")
	}
	end(join)
	line(old, "stop")
	end(old)
	end(post("/watch", body))
	first, _ := watch()
	second, _ := watch()
	left := post("/apply", key+" leave")
	line(left, "left")
	end(left)
	for _, w := range []*bufio.Scanner{first, second} {
		line(w, "stop")
		end(w)
	}
	keys("")
	if machines, _ := a.Machines(); len(machines) != 0 {
		t.Fatal("machine remained after leave")
	}
}

func TestForwardCancellationAndCapacity(t *testing.T) {
	a := open(t, t.TempDir(), time.Now)
	key := publicKey(100)
	_, code, _ := KeyIdentity(key)
	join := func() *httptest.ResponseRecorder {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		req := httptest.NewRequestWithContext(ctx, "POST", "/apply", strings.NewReader(key+" join laptop"))
		req.Header.Set("X-GuildBotics-SSH", "1")
		w := httptest.NewRecorder()
		a.forward("8765", "/apply").ServeHTTP(w, req)
		return w
	}
	if w := join(); w.Code != 200 || w.Body.String() != code+"\n" {
		t.Fatal("expected only the approval code")
	}
	if _, pending := a.Machines(); len(pending) != 0 {
		t.Fatal("cancelled request still pending")
	}
	for i := range maxApplications {
		if _, _, err := a.Apply(publicKey(byte(i)), "studio"); err != nil {
			t.Fatal(err)
		}
	}
	w := join()
	if w.Code != 403 || w.Body.Len() != 0 {
		t.Fatalf("expected refusal, got %d", w.Code)
	}
}
