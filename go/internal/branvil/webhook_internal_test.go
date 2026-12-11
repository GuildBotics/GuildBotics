package branvil

import (
	"context"
	"net/http"
	"testing"
	"testing/synctest"
	"time"
)

type waitForRequest struct{}

func (waitForRequest) RoundTrip(req *http.Request) (*http.Response, error) {
	<-req.Context().Done()
	return nil, req.Context().Err()
}

func TestWebhookDeadlineOmitsTheCredential(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		err := deliverWebhook(ctx, &http.Client{Transport: waitForRequest{}}, "http://127.0.0.1/fixture-credential", "notice")
		if err == nil || err.Error() != "the webhook request timed out" {
			t.Errorf("timeout: %v", err)
		}
	})
}
