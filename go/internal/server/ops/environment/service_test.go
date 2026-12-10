package environment

import (
	"context"
	"log/slog"
	"testing"
)

func TestServerShutdownCancelsBuildWorkWithoutPublishingAFailure(t *testing.T) {
	t.Parallel()
	s := &Service{Log: slog.New(slog.DiscardHandler)}
	workspace := t.TempDir()
	s.BeginBuild(workspace)
	ctx, cancel := context.WithCancel(t.Context())
	started, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		s.RunBuild(ctx, workspace, "en", func(ctx context.Context, _ func(string)) error {
			close(started)
			<-ctx.Done()
			return ctx.Err()
		})
	}()
	<-started
	cancel()
	<-ended
	if lines := s.outputs.Lines(workspace); len(lines) != 0 {
		t.Errorf("output %v", lines)
	}
}
