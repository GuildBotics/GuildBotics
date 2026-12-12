// Package memberruntest joins a Hub's and a runner's member-run relays for
// tests. Only tests import it.
package memberruntest

import (
	"context"
	"net/http"
	"sync"
	"testing"

	"github.com/coder/websocket"

	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/protocol/memberrun"
)

// Pair is a Hub's relay and a runner's, joined by one WebSocket, and the
// controls each receives.
type Pair struct {
	Hub, Runner     *memberrun.Relay
	HubIn, RunnerIn <-chan []byte
}

// Paired joins a Hub relay that dials the loopback ports to a runner relay
// over an in-memory WebSocket, which runs on a synctest bubble's clock. Both
// stop with ctx or at the end of the test, which waits for them.
func Paired(t *testing.T, ctx context.Context, ports []uint16) Pair {
	t.Helper()
	accepted := make(chan *websocket.Conn, 1)
	client := basetest.ServeInMemory(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
		if err == nil {
			accepted <- conn
		}
	}))
	runnerConn, _, err := websocket.Dial(ctx, "ws://hub/stream", &websocket.DialOptions{
		HTTPClient: client, CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		t.Fatal(err)
	}
	hub, runner := memberrun.NewRelay(ctx, ports), memberrun.NewRelay(ctx, nil)
	hubIn, runnerIn := make(chan []byte, 2), make(chan []byte, 2)
	var drivers sync.WaitGroup
	hubConn := <-accepted
	drivers.Go(func() { hub.Connect(hubConn, hubIn) })
	drivers.Go(func() { runner.Connect(runnerConn, runnerIn) })
	t.Cleanup(func() {
		hub.Stop()
		runner.Stop()
		drivers.Wait()
	})
	return Pair{hub, runner, hubIn, runnerIn}
}
