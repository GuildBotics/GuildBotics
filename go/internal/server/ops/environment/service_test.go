package environment

import (
	"context"
	"log/slog"
	"slices"
	"testing"

	"guildbotics/go/internal/workspace"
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

func TestHostTracksRegisteredWorkspaces(t *testing.T) {
	t.Parallel()
	s := &Service{Data: t.TempDir()}
	other := t.TempDir()
	check := func(want bool) {
		t.Helper()
		host, err := s.host()
		if err != nil || slices.Contains(host.Registered, other) != want {
			t.Fatalf("registered %v, want presence %t: %v", host.Registered, want, err)
		}
	}
	if err := workspace.Register(s.Data, other); err != nil {
		t.Fatal(err)
	}
	check(true)
	if _, err := workspace.Unregister(s.Data, other); err != nil {
		t.Fatal(err)
	}
	check(false)
}
