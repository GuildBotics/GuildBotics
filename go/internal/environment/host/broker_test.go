package host

import (
	"context"
	"encoding/json/v2"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/wire"
)

const testPerson = "mirabel"

func testInvocation(cwd string, readOnly bool) Invocation {
	return Invocation{PersonID: testPerson, RunID: "run", TraceID: "trace", WorkKind: "ticket",
		WorkIdentity: "87", Cwd: cwd, Access: wire.CommandAccess{ReadOnly: readOnly}}
}

func memberRequest(grant, command string) MemberRequest {
	return MemberRequest{Arguments: []string{command, "--person=" + testPerson}, TurnGrant: grant}
}

// memberCLI is a member CLI running text, written by a child process: a
// file this process wrote could still be open for writing in another
// test's fork when it runs (Go issue 22315).
func memberCLI(t *testing.T, text string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in is a shell script")
	}
	program := filepath.Join(t.TempDir(), "member-cli")
	write := exec.Command("/bin/sh", "-c", `/bin/cat > "$1" && /bin/chmod 700 "$1"`, "sh", program)
	write.Stdin = strings.NewReader("#!/bin/sh\n" + text + "\n")
	write.Env = []string{}
	if output, err := write.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	return program
}

// sentence is the English sentence of the broker's key name, which must be
// in the locale files.
func sentence(t *testing.T, name string) string {
	t.Helper()
	text := base.T("en", brokerKeys+name)
	if text == brokerKeys+name {
		t.Fatalf("no sentence for %s", name)
	}
	return text
}

func wantRefusal(t *testing.T, result MemberResult, name string) {
	t.Helper()
	if result.ExitCode != 2 || result.Stdout != "" || result.Stderr != sentence(t, name) {
		t.Errorf("result %+v, want the refusal %s", result, name)
	}
}

func TestANativeOperationKeepsTheSerialSlotPastItsTimeoutAndShutdownWaitsForIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var tracker sync.WaitGroup
		started, release := make(chan struct{}), make(chan struct{})
		writes := 0
		broker := NewNativeBroker(context.Background(), testInvocation("/guest", false),
			func(ctx context.Context, arguments []string, stdin string, invocation Invocation) MemberResult {
				if !slices.Equal(arguments, []string{"help"}) || stdin != "body" || invocation.PersonID != testPerson {
					t.Errorf("handler got %q %q %+v", arguments, stdin, invocation)
				}
				close(started)
				<-release
				writes++
				return MemberResult{Stdout: "finished"}
			}, &tracker)
		broker.timeout = time.Millisecond
		grant := broker.Activate()
		result := broker.Execute(t.Context(), MemberRequest{Arguments: []string{"help"}, Stdin: "body", TurnGrant: grant})
		if result.ExitCode != 124 || result.Stderr != sentence(t, "timed_out") {
			t.Fatalf("timed out: %+v", result)
		}
		<-started
		broker.Deactivate()
		broker.Close()
		waited := make(chan struct{})
		go func() { tracker.Wait(); close(waited) }()
		synctest.Wait()
		select {
		case <-waited:
			t.Fatal("the tracker ended before the accepted write")
		default:
		}
		if writes != 0 {
			t.Fatal("wrote before release")
		}
		close(release)
		<-waited
		broker.Settle()
		if writes != 1 {
			t.Errorf("writes %d", writes)
		}
		wantRefusal(t, broker.Execute(t.Context(), MemberRequest{Arguments: []string{"help"}, TurnGrant: grant}), "closed")
	})
}

func TestEveryPersonSpellingAndWorkspaceOverrideIsChecked(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"context", "--person", "other"},
		{"context", "--person=other"},
		{"context", "--person", testPerson, "--person=other"},
		{"context", "--person=" + testPerson, "--workspace=/elsewhere"},
		{"context"},
		{"context", "--person"},
	} {
		if rejection(args, testPerson) == "" {
			t.Errorf("%q was accepted", args)
		}
	}
	for _, args := range [][]string{{"help"}, {"context", "--person=" + testPerson}} {
		if reason := rejection(args, testPerson); reason != "" {
			t.Errorf("%q: %s", args, reason)
		}
	}
}

func TestAnExpiredGrantNeverStartsTheProgram(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	broker := NewBroker(context.Background(), filepath.Join(dir, "not-a-cli"), []string{}, testInvocation(dir, true))
	grant := broker.Activate()
	broker.Deactivate()
	wantRefusal(t, broker.Execute(t.Context(), MemberRequest{Arguments: []string{"help"}, TurnGrant: grant}), "grant_invalid")
}

func TestTheMemberCLIGetsLiteralArgumentsStdinAndTheHostInvocation(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	program := memberCLI(t, `printf '%s|%s|%s|' "$1" "$2" "$GUILDBOTICS_RUN_ID"
printf '%s\n' "$GUILDBOTICS_MEMBER_INVOCATION" "$GUILDBOTICS_TRACE_ID" "$GUILDBOTICS_WORK_KIND" "$GUILDBOTICS_WORK_IDENTITY"
cat`)
	broker := NewBroker(context.Background(), program, basetest.NewEnv(t).List(), testInvocation(dir, true))
	stale := broker.Activate()
	grant := broker.Activate()
	wantRefusal(t, broker.Execute(t.Context(), memberRequest(stale, "help")), "grant_invalid")
	for range 2 {
		request := memberRequest(grant, "context")
		request.Stdin = "literal $(false)"
		result := broker.Execute(t.Context(), request)
		if result.ExitCode != 0 {
			t.Fatalf("%+v", result)
		}
		head, rest, _ := strings.Cut(result.Stdout, "\n")
		prefix, invocation, _ := strings.Cut(head, "member|context|run|")
		if prefix != "" {
			t.Fatalf("stdout %q", result.Stdout)
		}
		var metadata struct {
			PersonID string `json:"person_id"`
			Cwd      string `json:"cwd"`
			Access   struct {
				ReadOnly bool `json:"read_only"`
			} `json:"access"`
		}
		if err := json.Unmarshal([]byte(invocation), &metadata); err != nil {
			t.Fatal(err)
		}
		if metadata.PersonID != testPerson || metadata.Cwd != dir || !metadata.Access.ReadOnly {
			t.Errorf("invocation %s", invocation)
		}
		if rest != "trace\nticket\n87\nliteral $(false)" {
			t.Errorf("rest %q", rest)
		}
	}
}

func TestAnInterruptRefusesNewOperationsWhileTheAcceptedWriteFinishes(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		started, release := make(chan struct{}), make(chan struct{})
		var writes [][]string
		interrupted, interrupt := context.WithCancel(context.Background())
		broker := NewNativeBroker(interrupted, testInvocation("/guest", true),
			func(_ context.Context, arguments []string, _ string, _ Invocation) MemberResult {
				close(started)
				<-release
				writes = append(writes, arguments)
				return MemberResult{Stdout: "published"}
			}, nil)
		grant := broker.Activate()
		accepted := make(chan MemberResult)
		go func() { accepted <- broker.Execute(t.Context(), memberRequest(grant, "publish")) }()
		<-started
		interrupt()
		later := make(chan MemberResult)
		go func() { later <- broker.Execute(t.Context(), memberRequest(grant, "comment")) }()
		settled := make(chan struct{})
		go func() { broker.Settle(); close(settled) }()
		synctest.Wait()
		select {
		case <-settled:
			t.Fatal("settle did not wait for the accepted write")
		default:
		}
		close(release)
		if result := <-accepted; result.Stdout != "published" {
			t.Errorf("accepted %+v", result)
		}
		<-settled
		wantRefusal(t, <-later, "closed")
		if !slices.EqualFunc(writes, [][]string{{"publish", "--person=" + testPerson}}, slices.Equal) {
			t.Errorf("writes %q", writes)
		}
	})
}

func TestATimeoutAndACancelledRequestReleaseTheSerialSlot(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	program := memberCLI(t, `case "$2" in context) exec sleep 30;; *) printf done;; esac`)
	broker := NewBroker(context.Background(), program, basetest.NewEnv(t).List(), testInvocation(dir, true))
	grant := broker.Activate()
	broker.timeout = 30 * time.Millisecond
	wantRefusal(t, broker.Execute(t.Context(), memberRequest(grant, "context")), "cli_timed_out")
	broker.timeout = memberTimeout
	if result := broker.Execute(t.Context(), memberRequest(grant, "help")); result.Stdout != "done" {
		t.Fatalf("after the timeout: %+v", result)
	}
	broker.serial <- struct{}{} // busy
	ctx, cancel := context.WithCancel(t.Context())
	queued := make(chan MemberResult)
	go func() { queued <- broker.Execute(ctx, memberRequest(grant, "context")) }()
	cancel()
	wantRefusal(t, <-queued, "cancelled")
	broker.Deactivate()
	<-broker.serial
	wantRefusal(t, broker.Execute(t.Context(), memberRequest(grant, "help")), "grant_invalid")
	fresh := broker.Activate()
	if result := broker.Execute(t.Context(), memberRequest(fresh, "help")); result.Stdout != "done" {
		t.Fatalf("fresh grant: %+v", result)
	}
	broker.Close()
	wantRefusal(t, broker.Execute(t.Context(), memberRequest(fresh, "help")), "closed")
}

func TestOversizedOutputIsBoundedWithoutWaitingForABlockedChild(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	broker := NewBroker(context.Background(), memberCLI(t, "head -c 20971520 /dev/zero"),
		basetest.NewEnv(t).List(), testInvocation(dir, true))
	broker.timeout = 2 * time.Second
	wantRefusal(t, broker.Execute(t.Context(), memberRequest(broker.Activate(), "help")), "output_too_large")
}

func TestStdinPastTheLimitIsRefused(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	broker := NewBroker(context.Background(), filepath.Join(dir, "not-a-cli"), []string{}, testInvocation(dir, true))
	request := memberRequest(broker.Activate(), "help")
	request.Stdin = strings.Repeat("x", stdinLimit+1)
	wantRefusal(t, broker.Execute(t.Context(), request), "stdin_too_large")
}
