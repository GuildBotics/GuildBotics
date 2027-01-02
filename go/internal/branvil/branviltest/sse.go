package branviltest

import (
	"bufio"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/branvil"
)

// Events is a subscription to the service's server-sent events.
type Events struct {
	t      testing.TB
	body   *bufio.Reader
	closer func()
	seen   strings.Builder
}

// Events subscribes to GET /api/v1/events with token as its Bearer token
// and requires 200. The subscription is open once this returns, and lives
// until Close or the end of the test.
func (s *Server) Events(token string) *Events {
	s.t.Helper()
	req, err := http.NewRequestWithContext(s.t.Context(), "GET", s.URL+branvil.APIPrefix+"/events", nil)
	if err != nil {
		s.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := s.client.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		s.t.Fatalf("GET /events: %d", resp.StatusCode)
	}
	e := &Events{t: s.t, body: bufio.NewReader(resp.Body), closer: func() { resp.Body.Close() }}
	s.t.Cleanup(e.Close)
	return e
}

// expectWithin is how long Expect waits for the changes: they follow the
// request that made them at once.
const expectWithin = 10 * time.Second

// Expect reads the stream until every expected change has arrived, each
// as the fields of one payload, and fails the test when the stream ends
// first, or when they have not arrived within expectWithin, which ends it.
func (e *Events) Expect(expected ...map[string]any) {
	e.t.Helper()
	defer time.AfterFunc(expectWithin, e.Close).Stop()
	for {
		pending := false
		for _, change := range expected {
			if !HasChange(e.seen.String(), change) {
				pending = true
			}
		}
		if !pending {
			return
		}
		line, err := e.body.ReadString('\n')
		e.seen.WriteString(line)
		if err != nil {
			e.t.Fatalf("the events ended (%v) before %v:\n%s", err, expected, e.seen.String())
		}
	}
}

// Received is whether change, as Expect takes it, has arrived by the last
// change Expect waited for.
func (e *Events) Received(change map[string]any) bool { return HasChange(e.seen.String(), change) }

// Close ends the subscription.
func (e *Events) Close() { e.closer() }

// HasChange is whether one data payload of the event stream text has every
// field of expected, with values as encoding/json decodes them; other
// fields are ignored.
func HasChange(text string, expected map[string]any) bool {
	for _, line := range strings.Split(text, "\n") {
		data, ok := strings.CutPrefix(line, "data: ")
		var event map[string]any
		if !ok || json.Unmarshal([]byte(data), &event) != nil {
			continue
		}
		matches := true
		for key, value := range expected {
			if got, ok := event[key]; !ok || !reflect.DeepEqual(got, value) {
				matches = false
			}
		}
		if matches {
			return true
		}
	}
	return false
}
