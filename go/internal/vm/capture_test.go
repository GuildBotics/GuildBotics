package vm

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"

	msb "github.com/superradcompany/microsandbox/sdk/go"
)

func ended(events ...*msb.ExecEvent) entryEvents {
	stream := make(entryEvents, len(events))
	for _, event := range events {
		stream <- event
	}
	close(stream)
	return stream
}

func exited(code int) *msb.ExecEvent {
	return &msb.ExecEvent{Kind: msb.ExecEventExited, ExitCode: code}
}

func failureKey(err error) string {
	if f, ok := errors.AsType[*Failure](err); ok {
		return f.Key + " " + f.Text("en")
	}
	return "not a failure: " + err.Error()
}

func TestWorktreeCaptureRefusesFailedExitsAndOversizedOutput(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		events []*msb.ExecEvent
		limit  int
		want   string
	}{
		{[]*msb.ExecEvent{stdout("1234"), exited(0)}, 3, runtimeKeys + "output_limit it wrote more than 3 bytes"},
		{[]*msb.ExecEvent{exited(9)}, 10, runtimeKeys + "exit_code exit code 9"},
		{nil, 10, runtimeKeys + "exit_code exit code -1"},
	} {
		_, err := captureEvents(t.Context(), ended(c.events...), c.limit, discard())
		if got := failureKey(err); got != c.want {
			t.Errorf("%q, want %q", got, c.want)
		}
	}
	output, err := captureEvents(t.Context(), ended(stdout("12"), stdout("3"), exited(0)), 3, discard())
	if err != nil || string(output) != "123" {
		t.Errorf("%q %v", output, err)
	}
}

func TestGuestOutputKeepsExitStatusAndFailureCategories(t *testing.T) {
	t.Parallel()
	output, err := readGuestOutput(t.Context(), ended(stdout("abc"),
		&msb.ExecEvent{Kind: msb.ExecEventStderr, Data: []byte("cause")}, exited(7)), 3)
	if err != nil || output.Code != 7 || string(output.Stdout) != "abc" || string(output.Stderr) != "cause" {
		t.Errorf("%+v %v", output, err)
	}
	for _, c := range []struct {
		events []*msb.ExecEvent
		key    string
	}{
		{[]*msb.ExecEvent{{Kind: msb.ExecEventStdout, Data: make([]byte, 4)}}, "guest_stdout_limit"},
		{[]*msb.ExecEvent{{Kind: msb.ExecEventStderr, Data: make([]byte, stderrLimit+1)}}, "guest_stderr_limit"},
		{nil, "guest_stream_closed"},
	} {
		_, err := readGuestOutput(t.Context(), ended(c.events...), 3)
		if f, ok := errors.AsType[*Failure](err); !ok || f.Key != guestKeys+c.key {
			t.Errorf("%v, want %s", err, c.key)
		}
	}
	// Past its deadline, a process has timed out.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = readGuestOutput(ctx, make(entryEvents), 3)
	if f, ok := errors.AsType[*Failure](err); !ok || f.Key != guestKeys+"guest_timeout" {
		t.Errorf("%v", err)
	}
}

// recordedInput records what is written to it, and whether it was closed.
type recordedInput struct {
	bytes.Buffer
	closed bool
}

func (in *recordedInput) WriteCtx(_ context.Context, data []byte) (int, error) { return in.Write(data) }
func (in *recordedInput) Close() error                                         { in.closed = true; return nil }

func TestAProcessWhoseInputIsKnownIsFedItWholeAndThenItsEnd(t *testing.T) {
	t.Parallel()
	for _, stdin := range [][]byte{nil, bytes.Repeat([]byte{7}, 5<<20+73)} {
		in := &recordedInput{}
		feed(t.Context(), in, stdin)()
		if !bytes.Equal(in.Bytes(), stdin) || !in.closed {
			t.Errorf("%d bytes written of %d, closed %v", in.Len(), len(stdin), in.closed)
		}
	}
}

func TestAMemberProcessInheritsHomeTimeZoneAndLanguageWithExplicitOverrides(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the guest's side runs on the host's Unix tools")
	}
	command := map[string]string{"HOME": "/guest/member", "TZ": "Asia/Tokyo", "LANGUAGE": "ja"}
	env := guestEnvironment(command, map[string]string{"GIT_TERMINAL_PROMPT": "0"})
	run := func(dir string, name string, args ...string) string {
		t.Helper()
		cmd := exec.Command(name, args...)
		cmd.Dir = dir
		cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
		for k, v := range env {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %q: %v: %s", name, args, err, output)
		}
		return string(output)
	}
	dir := t.TempDir()
	if got := run(dir, "sh", "-c", `printf '%s\n' "$HOME" "$TZ" "$LANGUAGE" "$GIT_TERMINAL_PROMPT"; date +%z`); got != "/guest/member\nAsia/Tokyo\nja\n0\n+0900\n" {
		t.Errorf("%q", got)
	}
	run(dir, "git", "init", "-q")
	run(dir, "git", "-c", "user.name=Member", "-c", "user.email=member@example.test", "commit", "-q", "--allow-empty", "-m", "environment")
	if got := strings.TrimSpace(run(dir, "git", "log", "-1", "--format=%ai")); !strings.HasSuffix(got, "+0900") {
		t.Errorf("%q", got)
	}
	changed := guestEnvironment(command, map[string]string{"TZ": "UTC"})
	if changed["TZ"] != "UTC" || changed["HOME"] != "/guest/member" || command["TZ"] != "Asia/Tokyo" {
		t.Errorf("%v %v", changed, command)
	}
}
