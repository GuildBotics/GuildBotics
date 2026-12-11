package scheduler

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/server/ops/execution"
)

func TestStartRefusesShutdownRequestedDuringDrain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root := t.TempDir()
		boundary := &execution.Boundary{}
		service := New(boundary, time.Now)
		entered, release := make(chan struct{}), make(chan struct{})
		ran := make(chan error, 1)
		go func() {
			ran <- boundary.Run(t.Context(), execution.Admission{
				Workspace: root, Identity: root, Now: time.Now, Log: slog.New(slog.DiscardHandler),
				Record: observability.RunRecord{
					SchemaVersion: base.SharedRecordSchemaVersion, RunID: "fixture", WorkKind: "command",
					MemberID: "alice", DeviceID: "machine", Source: "manual",
					StartedAt: base.FormatRFC3339(time.Now().UTC()), Status: observability.Running,
				},
			}, func(context.Context) observability.RunState {
				close(entered)
				<-release
				return observability.Succeeded
			})
		}()
		select {
		case <-entered:
		case err := <-ran:
			t.Fatalf("work was never admitted: %v", err)
		}

		boundary.Drain()
		stop := make(chan struct{})
		started := make(chan error, 1)
		go func() {
			started <- service.Start(t.Context(), Options{Stopping: func() bool {
				select {
				case <-stop:
					return true
				default:
					return false
				}
			}})
		}()
		synctest.Wait()
		select {
		case err := <-started:
			close(release)
			t.Fatalf("service returned while work drained: %v", err)
		default:
		}
		close(stop)
		close(release)
		if err := <-ran; err != nil {
			t.Fatal(err)
		}
		if err := <-started; !errors.Is(err, ErrServerStopping) {
			t.Fatalf("start after shutdown = %v", err)
		}
		if state := service.View()["scheduler"].(map[string]any)["state"]; state != "stopped" {
			t.Fatalf("refused start changed scheduler state to %v", state)
		}
	})
}
