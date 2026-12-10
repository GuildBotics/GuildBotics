package vm

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"
	"unicode"

	"guildbotics/go/internal/base"

	msb "github.com/superradcompany/microsandbox/sdk/go"
)

// Process is a process to run in a microVM: its argv, working directory,
// environment (the image's, with these set) and standard input.
type Process struct {
	Argv  []string
	Cwd   string
	Env   map[string]string
	Stdin []byte
}

// Stop ends the wait for a process's reply: Cancelled at once, Interrupted
// once the process, asked to interrupt (signal 15), has not replied within
// a minute. A nil channel never fires.
type Stop struct {
	Cancelled, Interrupted <-chan struct{}
}

// Ended is how a process ended: the first line of its standard output with
// its newline, if it wrote one, and its exit code, -1 when it had not exited.
type Ended struct {
	Reply []byte
	Code  int
}

const (
	// replyLimit is the most a reply may hold.
	replyLimit = 10 << 20
	// logDrain is how long what a process logs after its reply is waited for.
	logDrain = 2 * time.Second
	// interruptGrace is how long an interrupted process has to reply.
	interruptGrace = 60 * time.Second
	// interruptSignal asks a process to interrupt its work.
	interruptSignal = 15
	// maxLogLine is the most of one line of a process's log that is kept.
	maxLogLine = 1 << 14
)

// Exec runs p in the microVM and reads its reply, relaying what it logs to
// standard error. A process the stop gives up on is killed.
func (m *Machine) Exec(ctx context.Context, p Process, stop Stop) (Ended, error) {
	execFailed := func(cause error) error {
		return failure("exec_failed", cause, "command", p.Argv[0])
	}
	handle, err := m.sandbox.ExecStream(ctx, p.Argv[0], p.Argv[1:],
		msb.WithExecCwd(p.Cwd), msb.WithExecEnv(p.Env), msb.WithExecStdinPipe())
	if err != nil {
		return Ended{}, execFailed(err)
	}
	return execute(ctx, handle, handle.TakeStdin(), p.Stdin, stop, execFailed, m.log)
}

// session is a running process's exec session, as an exec handle is.
type session interface {
	events
	Signal(ctx context.Context, signal int) error
	Kill(ctx context.Context) error
	Close() error
}

// input is a running process's standard input, as an exec handle's is.
type input interface {
	WriteCtx(ctx context.Context, data []byte) (int, error)
	Close() error
}

// execute writes stdin to the process of s and reads its reply; one the
// stop gives up on is killed. The session is closed once the input is done
// with.
func execute(ctx context.Context, s session, in input, stdin []byte, stop Stop,
	execFailed func(error) error, log *slog.Logger) (Ended, error) {
	writing, stopWriting := context.WithCancel(ctx)
	written := make(chan struct{})
	go func() {
		defer close(written)
		// A process that exits before reading its input refuses the rest.
		if _, err := in.WriteCtx(writing, stdin); err == nil {
			_ = in.Close()
		}
	}()
	defer func() {
		stopWriting()
		<-written
		_ = s.Close()
	}()
	interrupt := func() {
		if err := s.Signal(ctx, interruptSignal); err != nil {
			log.Warn("the process could not be asked to interrupt", "error", err)
		}
	}
	if ended, err, replied := awaitReply(ctx, s, stop, interruptGrace, interrupt, execFailed, log); replied {
		return ended, err
	}
	// The kill outlives the cancellation that may have asked for it.
	killing := context.WithoutCancel(ctx)
	_ = s.Kill(killing)
	killed, cancel := context.WithTimeout(killing, stopTimeout)
	defer cancel()
	for {
		event, err := s.Recv(killed)
		if err != nil || event.Kind == msb.ExecEventExited || event.Kind == msb.ExecEventFailed ||
			event.Kind == msb.ExecEventDone {
			break
		}
	}
	return Ended{}, &Failure{Key: "cli.server.member_runner_interrupted"}
}

// events are a running process's events, as an exec handle gives them.
type events interface {
	Recv(ctx context.Context) (*msb.ExecEvent, error)
}

// awaitReply reads the reply until stop ends the wait for it: cancellation
// at once, an interrupt once the process, asked through interrupt, has not
// replied within grace. False when the wait ended without a reply; the
// events are no longer read then.
func awaitReply(ctx context.Context, from events, stop Stop, grace time.Duration, interrupt func(),
	execFailed func(error) error, log *slog.Logger) (Ended, error, bool) {
	reading, cancel := context.WithCancel(ctx)
	type read struct {
		ended Ended
		err   error
	}
	done := make(chan read, 1)
	go func() {
		ended, err := readReply(reading, from, execFailed, log)
		done <- read{ended, err}
	}()
	// The reader stops at once, and only then may another read the events.
	giveUp := func() (Ended, error, bool) {
		cancel()
		<-done
		return Ended{}, nil, false
	}
	interrupted, graceOver := stop.Interrupted, (<-chan time.Time)(nil)
	for {
		select {
		case <-stop.Cancelled:
			return giveUp()
		case result := <-done:
			cancel()
			select {
			case <-stop.Cancelled:
				return Ended{}, nil, false
			default:
				return result.ended, result.err, true
			}
		case <-interrupted:
			interrupted = nil
			interrupt()
			graceOver = time.After(grace)
		case <-graceOver:
			return giveUp()
		}
	}
}

// readReply reads the reply, the first line of standard output, and once it
// has one, what is logged until the process exits or logDrain has passed.
func readReply(ctx context.Context, from events, execFailed func(error) error, log *slog.Logger) (Ended, error) {
	ended := Ended{Code: -1}
	relay := logRelay{log: log, level: slog.LevelInfo}
	defer relay.flush()
reading:
	for !bytes.HasSuffix(ended.Reply, []byte("\n")) {
		event, err := from.Recv(ctx)
		if err != nil {
			break
		}
		switch event.Kind {
		case msb.ExecEventStdout:
			data := event.Data
			if end := bytes.IndexByte(data, '\n'); end >= 0 {
				data = data[:end+1]
			}
			ended.Reply = append(ended.Reply, data...)
			if len(ended.Reply) > replyLimit {
				return Ended{}, failure("reply_too_large", nil)
			}
		case msb.ExecEventStderr:
			relay.feed(event.Data)
		case msb.ExecEventExited:
			ended.Code = event.ExitCode
			break reading
		case msb.ExecEventFailed:
			return Ended{}, execFailed(errors.New(event.Failure.Message))
		case msb.ExecEventDone:
			break reading
		}
	}
	if !bytes.HasSuffix(ended.Reply, []byte("\n")) {
		return ended, nil
	}
	// What follows the reply is the log's alone.
	draining, cancel := context.WithTimeout(ctx, logDrain)
	defer cancel()
	for {
		event, err := from.Recv(draining)
		if err != nil {
			return ended, nil
		}
		switch event.Kind {
		case msb.ExecEventStderr:
			relay.feed(event.Data)
		case msb.ExecEventExited:
			ended.Code = event.ExitCode
			return ended, nil
		case msb.ExecEventFailed, msb.ExecEventDone:
			return ended, nil
		}
	}
}

// logRelay logs what a process logs line by line at the level the line
// names ("INFO message"); a line that names none, as a traceback's, goes at
// the level of the one before.
type logRelay struct {
	log     *slog.Logger
	level   slog.Level
	pending []byte
}

// feed logs every line data ends; of each, only its first maxLogLine bytes.
func (r *logRelay) feed(data []byte) {
	r.pending = append(r.pending, data...)
	for {
		end := bytes.IndexByte(r.pending, '\n')
		if end < 0 {
			break
		}
		r.line(r.pending[:min(end+1, maxLogLine)])
		r.pending = r.pending[end+1:]
	}
	r.pending = r.pending[:min(len(r.pending), maxLogLine)]
}

func (r *logRelay) flush() {
	r.line(r.pending)
	r.pending = nil
}

var levels = map[string]slog.Level{
	"DEBUG": slog.LevelDebug, "INFO": slog.LevelInfo, "WARNING": slog.LevelWarn,
	"ERROR": slog.LevelError, "CRITICAL": slog.LevelError,
}

func (r *logRelay) line(line []byte) {
	text := strings.TrimRightFunc(base.UTF8Lossy(line), unicode.IsSpace)
	if name, rest, ok := strings.Cut(text, " "); ok {
		if level, named := levels[name]; named {
			r.level, text = level, rest
		}
	}
	if text != "" {
		r.log.Log(context.Background(), r.level, text)
	}
}
