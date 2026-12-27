package vm

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"time"

	"guildbotics/go/internal/base"

	msb "github.com/superradcompany/microsandbox/sdk/go"
)

// started is a process started in the microVM, fed its whole input.
type started struct {
	*msb.ExecHandle
	// done stops feeding the input and waits until that is over.
	done func()
}

// start runs argv in the microVM at cwd with env, feeding it stdin and
// closing it: a process that ends before reading it all refuses the rest,
// and only its exit says how it ended.
func (m *Machine) start(ctx context.Context, argv []string, cwd string, env map[string]string, stdin []byte, options ...msb.ExecOption) (started, error) {
	handle, err := m.sandbox.ExecStream(ctx, argv[0], argv[1:],
		append(options, msb.WithExecCwd(cwd), msb.WithExecEnv(env), msb.WithExecStdinPipe())...)
	if err != nil {
		return started{}, err
	}
	return started{handle, feed(ctx, handle.TakeStdin(), stdin)}, nil
}

// feed writes stdin to in and closes it, until done is called.
func feed(ctx context.Context, in input, stdin []byte) (done func()) {
	writing, stopWriting := context.WithCancel(ctx)
	written := make(chan struct{})
	go func() {
		defer close(written)
		if _, err := in.WriteCtx(writing, stdin); err == nil {
			_ = in.Close()
		}
	}()
	return func() {
		stopWriting()
		<-written
	}
}

// Capture runs argv in the microVM as root at / with env and input, and returns
// what it writes on standard output, up to limit bytes; what it logs goes to
// the machine's log. A process that does not exit with 0 fails.
func (m *Machine) Capture(ctx context.Context, argv []string, input []byte, env map[string]string, limit int) ([]byte, error) {
	p, err := m.start(ctx, argv, "/", env, input, msb.WithExecUser(rootUser))
	if err != nil {
		return nil, failure("exec_failed", err, "command", argv[0])
	}
	defer p.Close()
	defer p.done()
	return captureEvents(ctx, p, limit, m.log)
}

// captureEvents reads a process's standard output, up to limit bytes, until
// it exits.
func captureEvents(ctx context.Context, from events, limit int, log *slog.Logger) ([]byte, error) {
	var output []byte
	code := -1
reading:
	for {
		event, err := from.Recv(ctx)
		if err != nil {
			break
		}
		switch event.Kind {
		case msb.ExecEventStdout:
			output = append(output, event.Data...)
			if len(output) > limit {
				return nil, failure("output_limit", nil, "limit", strconv.Itoa(limit))
			}
		case msb.ExecEventStderr:
			log.Warn(base.UTF8Lossy(event.Data))
		case msb.ExecEventExited:
			code = event.ExitCode
			break reading
		case msb.ExecEventFailed:
			return nil, failure("exec_failed", errors.New(event.Failure.Message), "command", "")
		case msb.ExecEventDone:
			break reading
		}
	}
	if code != 0 {
		return nil, failure("exit_code", nil, "code", strconv.Itoa(code))
	}
	return output, nil
}

// GuestProcess is a process the host runs in a command's microVM on the
// guest's behalf: its argv, where, with what set over the command's
// environment, its input and how much of its standard output is read.
type GuestProcess struct {
	Argv  []string
	Cwd   string
	Env   map[string]string
	Stdin []byte
	Limit int
}

// Output is how a guest process ended: its exit code and what it wrote.
type Output struct {
	Code           int
	Stdout, Stderr []byte
}

// stderrLimit is the most a guest process may write on standard error.
const stderrLimit = 1 << 24

const guestKeys = "capabilities.member_git."

// guestFailure is a guest process's failure at stage, logged as it happens.
func (m *Machine) guestFailure(stage, reason string) error {
	m.log.Warn("Guest process failed", "stage", guestKeys+stage, "reason", reason)
	return &Failure{Key: guestKeys + stage, Params: []string{"reason", reason}}
}

// RunGuest runs p in the microVM with env, the command's environment,
// under it, until deadline or until cancelled is closed; a process that
// does not end in time is killed.
func (m *Machine) RunGuest(ctx context.Context, p GuestProcess, env map[string]string,
	deadline time.Time, cancelled <-chan struct{}) (Output, error) {
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	timedOut := &Failure{Key: guestKeys + "guest_timeout"}
	closed := &Failure{Key: guestKeys + "guest_closed"}
	select {
	case <-cancelled:
		return Output{}, closed
	default:
	}
	merged := guestEnvironment(env, p.Env)
	type result struct {
		output Output
		err    error
	}
	done := make(chan result, 1)
	reading, stop := context.WithCancel(ctx)
	defer stop()
	var handle *started
	go func() {
		s, err := m.start(reading, slices.Concat(m.within, p.Argv), p.Cwd, merged, p.Stdin)
		if err != nil {
			if reading.Err() != nil {
				done <- result{err: timedOut}
			} else {
				done <- result{err: m.guestFailure("guest_start_failed", err.Error())}
			}
			return
		}
		handle = &s
		output, err := m.readGuestOutput(reading, s, p.Limit)
		done <- result{output, err}
	}()
	var r result
	select {
	case r = <-done:
	case <-cancelled:
		stop()
		<-done
		r.err = closed
	}
	if handle != nil {
		defer handle.Close()
		defer handle.done()
	}
	if r.err == nil {
		return r.output, nil
	}
	if handle != nil {
		killing := context.WithoutCancel(ctx)
		_ = handle.Kill(killing)
		waiting, cancel := context.WithTimeout(killing, 2*time.Second)
		defer cancel()
		for {
			event, err := handle.Recv(waiting)
			if err != nil || event.Kind == msb.ExecEventExited || event.Kind == msb.ExecEventFailed || event.Kind == msb.ExecEventDone {
				break
			}
		}
	}
	return Output{}, r.err
}

// guestEnvironment is the command's environment with what a guest process
// sets over it.
func guestEnvironment(command, set map[string]string) map[string]string {
	merged := maps.Clone(command)
	if merged == nil {
		merged = map[string]string{}
	}
	maps.Copy(merged, set)
	return merged
}

// readGuestOutput reads a guest process's output until it exits; past its
// deadline, it has timed out.
func (m *Machine) readGuestOutput(ctx context.Context, from events, limit int) (Output, error) {
	output, err := readGuestOutput(ctx, from, limit)
	if f, ok := errors.AsType[*Failure](err); ok && f.Key != guestKeys+"guest_timeout" {
		m.log.Warn("Guest process failed", "stage", f.Key, "reason", f.Params[1])
	}
	if err == nil && output.Code != 0 {
		m.log.Warn("Guest process exited unsuccessfully", "code", output.Code)
	}
	return output, err
}

func readGuestOutput(ctx context.Context, from events, limit int) (Output, error) {
	fail := func(stage, reason string) error {
		return &Failure{Key: guestKeys + stage, Params: []string{"reason", reason}}
	}
	output := Output{Code: -1}
	for {
		event, err := from.Recv(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return Output{}, &Failure{Key: guestKeys + "guest_timeout"}
			}
			return Output{}, fail("guest_stream_closed", "")
		}
		switch event.Kind {
		case msb.ExecEventStdout:
			if len(output.Stdout)+len(event.Data) > limit {
				return Output{}, fail("guest_stdout_limit", strconv.Itoa(limit))
			}
			output.Stdout = append(output.Stdout, event.Data...)
		case msb.ExecEventStderr:
			if len(output.Stderr)+len(event.Data) > stderrLimit {
				return Output{}, fail("guest_stderr_limit", strconv.Itoa(stderrLimit))
			}
			output.Stderr = append(output.Stderr, event.Data...)
		case msb.ExecEventExited:
			output.Code = event.ExitCode
			return output, nil
		case msb.ExecEventFailed:
			return Output{}, fail("guest_execution_failed", event.Failure.Message)
		case msb.ExecEventDone:
			return Output{}, fail("guest_stream_closed", "")
		}
	}
}
