package integrations_test

import (
	"net/http"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"guildbotics/go/internal/integrations/slacktest"
)

// opens counts the socket addresses asked for.
func opens(double *slacktest.Double) int {
	count := 0
	for _, call := range double.Calls() {
		if call.Method == "apps.connections.open" {
			count++
		}
	}
	return count
}

func envelope(id, ts string) string {
	return `{"type":"events_api","envelope_id":"` + id + `","payload":{"event":{"type":"message","channel":"C","ts":"` + ts + `"}}}`
}

// An app token Slack refuses ends the reception for good: no retry, and a
// new start does nothing.
func TestPermanentSocketAuthNeverRetriesOrRestarts(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		double := slacktest.New(t)
		double.Reply("apps.connections.open", 200, refusal("invalid_auth"))
		listener := slackListener(t, double)
		if err := listener.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if !listener.AuthFailed() || listener.Terminated() {
			t.Fatalf("auth failed %v, terminated %v", listener.AuthFailed(), listener.Terminated())
		}
		_ = listener.Stop(t.Context())
		_ = listener.Start(t.Context())
		time.Sleep(time.Minute)
		synctest.Wait()
		if !listener.AuthFailed() || listener.Connected() || opens(double) != 1 {
			t.Errorf("auth failed %v, connected %v, opens %d", listener.AuthFailed(), listener.Connected(), opens(double))
		}
	})
}

// An open that hangs is given up after ten seconds and tried again a second
// later; a stop ends a hanging open at once.
func TestSocketOpenTimeoutRetriesAndStopCancelsAHangingOpen(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		double := slacktest.New(t)
		double.Hang("apps.connections.open")
		double.Hang("apps.connections.open")
		listener := slackListener(t, double)
		if err := listener.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if listener.Connected() || listener.AuthFailed() || opens(double) != 1 {
			t.Errorf("after the timeout: connected %v, auth failed %v, opens %d", listener.Connected(), listener.AuthFailed(), opens(double))
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if opens(double) != 2 {
			t.Errorf("opens %d a second later", opens(double))
		}
		stopped := time.Now()
		if err := listener.Stop(t.Context()); err != nil || time.Since(stopped) != 0 {
			t.Errorf("the stop took %v: %v", time.Since(stopped), err)
		}
		time.Sleep(20 * time.Second)
		synctest.Wait()
		if opens(double) != 2 {
			t.Errorf("opens %d after the stop", opens(double))
		}
	})
}

// Every envelope is acknowledged, but only a message in a conversation is
// queued; a frame that is not JSON is skipped.
func TestEnvelopesWithoutAConversationAreAckedAndNeverQueued(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		double := slacktest.New(t)
		double.Queue(slacktest.Socket{Frames: []string{
			"bad JSON",
			`{"type":"hello","envelope_id":"0"}`,
			`{"type":"events_api","payload":null,"envelope_id":"1"}`,
			`{"type":"events_api","payload":{"event":{"type":"reaction_added","channel":"C","ts":"1.0"}},"envelope_id":"2"}`,
			`{"type":"events_api","payload":{"event":{"type":"message","ts":"1.0"}},"envelope_id":"3"}`,
			`{"type":"events_api","payload":{"event":{"type":"message","channel":"C","ts":"1.0","subtype":"message_deleted"}},"envelope_id":"4"}`,
		}})
		listener := slackListener(t, double)
		if err := listener.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if acks := double.Acks(); !slices.Equal(acks, []string{"0", "1", "2", "3", "4"}) {
			t.Errorf("acks %v", acks)
		}
		_ = listener.Stop(t.Context())
		if events := listener.DrainEvents(); len(events) != 0 {
			t.Errorf("queued %v", ids(events))
		}
	})
}

// A ping goes out after twenty quiet seconds; a socket that sends no pong
// within twenty more is dropped and replaced a second later, and the
// keepalive holds on a socket that answers. Binary frames are read as text.
func TestWebsocketKeepaliveDetectsBlackholeAndReconnects(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		double := slacktest.New(t)
		double.Queue(slacktest.Socket{Silent: true},
			slacktest.Socket{Frames: []string{envelope("after-reconnect", "1.0")}, Binary: true})
		listener := slackListener(t, double)
		if err := listener.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		time.Sleep(39 * time.Second)
		synctest.Wait()
		if !listener.Connected() {
			t.Fatal("dropped before the pong was due")
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if listener.Connected() {
			t.Fatal("still connected without a pong")
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if !listener.Connected() || opens(double) != 2 {
			t.Fatalf("connected %v after %d opens", listener.Connected(), opens(double))
		}
		if events := listener.DrainEvents(); !slices.Equal(ids(events), []string{"1.0"}) ||
			!slices.Equal(double.Acks(), []string{"after-reconnect"}) {
			t.Errorf("queued %v, acks %v", ids(events), double.Acks())
		}
		for range 3 {
			time.Sleep(20 * time.Second)
			synctest.Wait()
			if !listener.Connected() || opens(double) != 2 {
				t.Errorf("connected %v after %d opens", listener.Connected(), opens(double))
			}
		}
		_ = listener.Stop(t.Context())
		if listener.Connected() || !listener.Terminated() {
			t.Errorf("after the stop: connected %v, terminated %v", listener.Connected(), listener.Terminated())
		}
	})
}

// A socket address whose TLS peer is not one fails the connection without
// a panic or an authentication failure, and the next open is tried.
func TestWebsocketTLSRejectsAnInvalidPeerWithoutPanicking(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		double := slacktest.New(t)
		double.Reply("apps.connections.open", http.StatusOK, ok(map[string]any{"url": "wss://slack.test/socket"}))
		listener := slackListener(t, double)
		if err := listener.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if listener.Connected() || listener.AuthFailed() || listener.Terminated() {
			t.Errorf("connected %v, auth failed %v, terminated %v", listener.Connected(), listener.AuthFailed(), listener.Terminated())
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if !listener.Connected() || opens(double) != 2 {
			t.Errorf("connected %v after %d opens", listener.Connected(), opens(double))
		}
		_ = listener.Stop(t.Context())
	})
}
