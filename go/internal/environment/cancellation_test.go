package environment

import (
	"context"
	"testing"
	"testing/synctest"
)

func TestCancellationAndFinishingExcludeEachOther(t *testing.T) {
	t.Parallel()
	var cancelled RunCancellation
	if !cancelled.Cancel() || !cancelled.IsCancelled() || cancelled.Finish() || !cancelled.Cancel() {
		t.Error("a cancelled run finished")
	}
	var finished RunCancellation
	if !finished.Finish() || finished.Cancel() || finished.IsCancelled() {
		t.Error("a finishing run was cancelled")
	}
	synctest.Test(t, func(t *testing.T) {
		var c RunCancellation
		stopped := make(chan struct{})
		go func() { <-c.Cancelled(); close(stopped) }()
		_, ok := UntilFinished(t.Context(), &c, func(ctx context.Context) int {
			c.Cancel()
			<-ctx.Done()
			return 1
		})
		<-stopped
		if ok {
			t.Error("a cancelled run finished")
		}
		if got, ok := UntilFinished(t.Context(), nil, func(context.Context) int { return 2 }); !ok || got != 2 {
			t.Errorf("%d %v", got, ok)
		}
	})
}
