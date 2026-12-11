package memberrun

import (
	"testing"
	"testing/synctest"
)

// A control whose last frame reached the socket was sent, even when the
// relay stops right after: the peer that got it may close the connection
// at once, as a runner does once the Hub acknowledged its result.
func TestAControlWrittenBeforeTheRelayStopsWasSent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := NewRelay(t.Context(), nil)
		sent := make(chan error, 1)
		go func() { sent <- r.SendControl([]byte("finished")) }()
		synctest.Wait()
		for range 2 {
			frame := <-r.out
			if frame.flushed != nil {
				close(frame.flushed)
			}
		}
		r.Stop()
		if err := <-sent; err != nil {
			t.Fatalf("the written control was refused: %v", err)
		}
	})
}
