package vm

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"guildbotics/go/internal/base/basetest"

	msb "github.com/superradcompany/microsandbox/sdk/go"
)

// entryEvents are a process's events; closed, the stream has ended.
type entryEvents chan *msb.ExecEvent

func (e entryEvents) Recv(ctx context.Context) (*msb.ExecEvent, error) {
	select {
	case event, ok := <-e:
		if !ok {
			return &msb.ExecEvent{Kind: msb.ExecEventDone}, nil
		}
		return event, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func stdout(text string) *msb.ExecEvent {
	return &msb.ExecEvent{Kind: msb.ExecEventStdout, Data: []byte(text)}
}

func failedToStart(err error) error { return err }

func discard() *slog.Logger { return slog.New(slog.DiscardHandler) }

// read reads the reply of events, the stream left open or ended after them.
func read(t *testing.T, events []*msb.ExecEvent, leaveOpen bool) (Ended, error) {
	t.Helper()
	stream := make(entryEvents, len(events))
	for _, event := range events {
		stream <- event
	}
	if !leaveOpen {
		close(stream)
	}
	return readReply(t.Context(), stream, failedToStart, discard())
}

func TestReplyIsFramedAcrossChunksAndBackgroundOutputDoesNotHoldItOpen(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		started := time.Now()
		ended, err := read(t, []*msb.ExecEvent{
			stdout(`{"text_output":`), stdout("\"done\"}\nbackground output"),
		}, true)
		if err != nil || string(ended.Reply) != "{\"text_output\":\"done\"}\n" || ended.Code != -1 {
			t.Fatalf("%q %d %v", ended.Reply, ended.Code, err)
		}
		if elapsed := time.Since(started); elapsed >= 3*time.Second {
			t.Errorf("the open stream held the reply for %s", elapsed)
		}
	})
}

func TestOversizedRepliesFailAndMissingRepliesKeepTheExitCode(t *testing.T) {
	t.Parallel()
	_, err := read(t, []*msb.ExecEvent{stdout(strings.Repeat("x", replyLimit+1))}, false)
	if failure, ok := errors.AsType[*Failure](err); !ok ||
		failure.Key != "intelligences.agent_environment.runtime.reply_too_large" {
		t.Errorf("an oversized reply: %v", err)
	}
	ended, err := read(t, []*msb.ExecEvent{{Kind: msb.ExecEventExited, ExitCode: 17}}, false)
	if err != nil || ended.Code != 17 || len(ended.Reply) != 0 {
		t.Errorf("a missing reply: %q %d %v", ended.Reply, ended.Code, err)
	}
}

// interrupted is a stop that has asked for an interrupt.
func interrupted() Stop {
	asked := make(chan struct{})
	close(asked)
	return Stop{Interrupted: asked}
}

func TestAnInterruptedEntryIsSignalledAndItsReplyWithinTheGraceIsKept(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		stream := make(entryEvents, 1)
		signalled := false
		ended, err, replied := awaitReply(t.Context(), stream, interrupted(), time.Minute, func() {
			signalled = true
			// The entry stops its turn, saves it, and replies in time.
			stream <- stdout("{\"text_output\":\"\"}\n")
		}, failedToStart, discard())
		if !signalled || !replied || err != nil || string(ended.Reply) != "{\"text_output\":\"\"}\n" {
			t.Errorf("signalled %v, replied %v: %q %v", signalled, replied, ended.Reply, err)
		}
	})
}

func TestAnInterruptedEntryThatDoesNotReplyIsGivenUpAfterTheGrace(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		started := time.Now()
		_, _, replied := awaitReply(t.Context(), make(entryEvents), interrupted(), time.Minute,
			func() {}, failedToStart, discard())
		if replied || time.Since(started) != time.Minute {
			t.Errorf("replied %v after %s", replied, time.Since(started))
		}
	})
}

func TestCancellationEndsTheWaitAtOnceWithoutAskingTheEntry(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		cancelled := make(chan struct{})
		go func() {
			time.Sleep(5 * time.Second)
			close(cancelled)
		}()
		started := time.Now()
		_, _, replied := awaitReply(t.Context(), make(entryEvents), Stop{Cancelled: cancelled}, time.Minute,
			func() { t.Error("a cancelled entry is not asked to interrupt") }, failedToStart, discard())
		if replied || time.Since(started) != 5*time.Second {
			t.Errorf("replied %v after %s", replied, time.Since(started))
		}
	})
}

func TestAnEntryThatIsNotInterruptedIsWaitedFor(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		stream := make(entryEvents, 1)
		go func() {
			time.Sleep(time.Hour)
			stream <- stdout("{}\n")
		}()
		ended, err, replied := awaitReply(t.Context(), stream, Stop{}, time.Minute,
			func() { t.Error("nothing asked the entry to interrupt") }, failedToStart, discard())
		if !replied || err != nil || string(ended.Reply) != "{}\n" {
			t.Errorf("replied %v: %q %v", replied, ended.Reply, err)
		}
	})
}

func TestTheLogKeepsTheLevelALineNamesForTheLinesAfterIt(t *testing.T) {
	t.Parallel()
	var logs basetest.Logs
	relay := logRelay{log: logs.Logger(), level: slog.LevelInfo}
	relay.feed([]byte("WARNING first\nTraceback\nINFO "))
	relay.feed([]byte("second\n\xffpartial"))
	relay.flush()
	if got := strings.Join(logs.Messages(), "|"); got != "first|Traceback|second|�partial" {
		t.Errorf("logged %q", got)
	}
}

// process is an exec session whose events are its own, and its input; it
// records what its kill and the wait after it were given.
type process struct {
	entryEvents
	in                 *unreadInput
	killed             bool
	killErr, awaitErr  error
	closedBeforeWrites bool
}

func (p *process) Recv(ctx context.Context) (*msb.ExecEvent, error) {
	if p.killed && p.awaitErr == nil {
		p.awaitErr = ctx.Err()
	}
	return p.entryEvents.Recv(ctx)
}

func (p *process) Signal(context.Context, int) error { return nil }

func (p *process) Kill(ctx context.Context) error {
	p.killed, p.killErr = true, ctx.Err()
	p.entryEvents <- &msb.ExecEvent{Kind: msb.ExecEventExited, ExitCode: 137}
	return nil
}

func (p *process) Close() error {
	p.closedBeforeWrites = !p.in.returned.Load()
	return nil
}

// unreadInput is a standard input the process never reads.
type unreadInput struct{ returned atomic.Bool }

func (in *unreadInput) WriteCtx(ctx context.Context, _ []byte) (int, error) {
	<-ctx.Done()
	in.returned.Store(true)
	return 0, ctx.Err()
}

func (in *unreadInput) Close() error { return nil }

func TestACancelledProcessIsKilledAndAwaitedPastTheCancellation(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		p := &process{entryEvents: make(entryEvents, 1), in: &unreadInput{}}
		_, err := execute(ctx, p, p.in, []byte("{}"), Stop{Cancelled: closed()}, failedToStart, discard())
		if failure, ok := errors.AsType[*Failure](err); !ok || failure.Key != "cli.server.member_runner_interrupted" {
			t.Errorf("%v", err)
		}
		if !p.killed || p.killErr != nil || p.awaitErr != nil {
			t.Errorf("killed %v with %v, awaited with %v", p.killed, p.killErr, p.awaitErr)
		}
	})
}

func TestTheInputIsDoneWithBeforeTheSessionCloses(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := &process{entryEvents: make(entryEvents, 2), in: &unreadInput{}}
		p.entryEvents <- stdout("{}\n")
		p.entryEvents <- &msb.ExecEvent{Kind: msb.ExecEventExited}
		ended, err := execute(t.Context(), p, p.in, []byte("{}"), Stop{}, failedToStart, discard())
		if err != nil || string(ended.Reply) != "{}\n" || ended.Code != 0 {
			t.Errorf("%q %d %v", ended.Reply, ended.Code, err)
		}
		if p.closedBeforeWrites {
			t.Error("the session closed while its input was written")
		}
	})
}
