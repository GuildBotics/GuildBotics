// Package remoterun tests a member run on an enrolled runner end to end:
// the client's worker against the Hub's side of the run, which only the
// Hub build holds both of.
package remoterun

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"guildbotics/go/internal/client"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/host"
	"guildbotics/go/internal/protocol/memberrun"
	"guildbotics/go/internal/protocol/memberrun/memberruntest"
	"guildbotics/go/internal/server/ops/memberruns"
	"guildbotics/go/internal/vm"
	"guildbotics/go/internal/wire"
)

func discard() *slog.Logger { return slog.New(slog.DiscardHandler) }

// encode is the packet of control and payload.
func encode(t *testing.T, control memberrun.Control, payload []byte) []byte {
	t.Helper()
	packet, err := memberrun.Encode(control, payload)
	if err != nil {
		t.Fatal(err)
	}
	return packet
}

// decoded is the control of packet and its payload.
func decoded(t *testing.T, packet []byte) (memberrun.Control, []byte) {
	t.Helper()
	control, payload, err := memberrun.Decode(packet)
	if err != nil {
		t.Fatal(err)
	}
	return control, payload
}

// invocation is aiko's ticket work, which the member window acts for.
var invocation = host.Invocation{PersonID: "aiko", RunID: "run", TraceID: "trace", WorkKind: "ticket",
	WorkIdentity: "ticket", Cwd: "/clones/work"}

// request is the member command of aiko's turn under grant.
func request(command, grant string) host.MemberRequest {
	return host.MemberRequest{Arguments: []string{command, "--person=aiko"}, TurnGrant: grant}
}

// An interrupted run's entry replies at once, while the write the member
// window accepted before goes on: it runs git in the runner's microVM,
// which serves it until the Hub, once the write settled, acknowledges the
// result. A request after the interrupt is refused.
func TestAnInterruptedRunFinishesItsAcceptedWriteInTheVMBeforeTheHubAcknowledges(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	pair := memberruntest.Paired(t, ctx, nil)
	hubInterrupted, interruptHub := context.WithCancel(ctx)
	defer interruptHub()
	hubStop := vm.Stop{Interrupted: hubInterrupted.Done()}
	runnerStop := client.NewMemberStop(ctx)
	defer runnerStop.Cancel()
	hubCommands, vmCommands := environment.NewGuestProcesses(), environment.NewGuestProcesses()
	var mu sync.Mutex
	var seen []string
	note := func(what string) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, what)
	}
	started, release := make(chan struct{}), make(chan struct{})
	// The member window's write: accepted, then it runs git in the
	// command's microVM.
	handler := func(ctx context.Context, _ []string, _ string, _ host.Invocation) host.MemberResult {
		close(started)
		<-release
		output, err := hubCommands.Execute(ctx, vm.GuestProcess{Argv: []string{"git", "push"}, Cwd: "/clones/work", Limit: 1024})
		if err != nil {
			return host.MemberResult{ExitCode: 1, Stderr: "the microVM was gone"}
		}
		return host.MemberResult{ExitCode: output.Code, Stdout: string(output.Stdout)}
	}
	broker := host.NewNativeBroker(hubInterrupted, invocation, handler, nil)
	grant := broker.Activate()
	written := make(chan host.MemberResult, 1)
	go func() { written <- broker.Execute(ctx, request("publish", grant)) }()
	<-started

	var wg sync.WaitGroup
	// The runner's microVM: it runs what the Hub sends until it stops.
	vmStopped := make(chan struct{})
	vmJobs, err := vmCommands.Take()
	if err != nil {
		t.Fatal(err)
	}
	wg.Go(func() {
		for {
			select {
			case job := <-vmJobs.Jobs():
				if !slices.Equal(job.Process.Argv, []string{"git", "push"}) {
					t.Errorf("the microVM ran %v", job.Process.Argv)
				}
				note("git push")
				job.Reply <- environment.GuestResult{Output: vm.Output{Code: 0, Stdout: []byte("pushed")}}
			case <-vmStopped:
				vmJobs.Close()
				vmJobs.Done()
				return
			}
		}
	})
	acknowledged := make(chan bool, 1)
	// The entry: asked to interrupt, it replies, and waits for the Hub.
	wg.Go(func() {
		select {
		case <-runnerStop.VM().Interrupted:
		case <-ctx.Done():
			return
		}
		note("interrupted")
		reply := memberrun.MemberReply{Reply: []byte(`{"failure":{"command":false,"type":"InterruptedForStop","message":"interrupted"}}`)}
		if err := pair.Runner.SendControl(encode(t, memberrun.Control{Kind: memberrun.ControlFinish,
			Finish: memberrun.Finish{Reply: reply}}, nil)); err != nil {
			t.Error(err)
		}
		note("replied")
		close(release)
		select {
		case ok := <-acknowledged:
			if !ok {
				t.Error("missing acknowledgement")
			}
		case <-ctx.Done():
		}
		close(vmStopped)
	})
	wg.Go(func() {
		interruptHub()
		// Refused from the interrupt, while the accepted write goes on.
		later := make(chan host.MemberResult, 1)
		go func() { later <- broker.Execute(ctx, request("comment", grant)) }()
		jobs, err := hubCommands.Take()
		if err != nil {
			t.Error(err)
			return
		}
		defer func() {
			jobs.Close()
			jobs.Done()
		}()
		packet, err := memberruns.RunCommands(ctx, pair.Hub, pair.HubIn, hubStop, jobs,
			func(reply wire.CommandReplyJson, err error) (wire.CommandReplyJson, error) {
				broker.Settle()
				return reply, err
			}, discard())
		if err != nil {
			t.Error(err)
			return
		}
		if control, payload := decoded(t, packet); control.Kind != memberrun.ControlFinish ||
			control.Finish.Reply.Failure != nil || len(payload) > 0 {
			t.Errorf("the Hub took %+v", control)
		}
		if result := <-later; result.ExitCode != 2 {
			t.Errorf("the request after the interrupt was answered %+v", result)
		}
		if err := pair.Hub.SendControl(encode(t, memberrun.Control{Kind: memberrun.ControlFinished}, nil)); err != nil {
			t.Error(err)
		}
	})
	client.ServeUntilFinished(vmCommands, pair.Runner, pair.RunnerIn, runnerStop, "en", acknowledged, map[uint64]string{}, t.TempDir())
	wg.Wait()
	pushed := <-written
	if pushed.ExitCode != 0 || pushed.Stdout != "pushed" {
		t.Errorf("the accepted write ended %+v", pushed)
	}
	if !slices.Equal(seen, []string{"interrupted", "replied", "git push"}) {
		t.Errorf("the order was %v", seen)
	}
	if runnerStop.Cancelled() {
		t.Error("the runner was stopped")
	}
}

// interruptAndStop is how long an interrupted run's runner has before the
// Hub stops it: the entry's interrupt grace (60 seconds) and a minute more.
const interruptAndStop = 120 * time.Second

// An interrupted runner that returns nothing is told to stop once the
// entry's grace is over, and the Hub gives up as it does on a stop.
func TestAnInterruptedRunnerThatReturnsNothingIsStoppedAfterTheGrace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pair := memberruntest.Paired(t, t.Context(), nil)
		interrupted := make(chan struct{})
		close(interrupted)
		started := time.Now()
		type control struct {
			kind memberrun.ControlKind
			at   time.Duration
		}
		seen := make(chan []control, 1)
		// The runner reads what the Hub asks and never answers.
		go func() {
			var got []control
			for len(got) < 2 {
				packet, open := <-pair.RunnerIn
				if !open {
					break
				}
				c, _ := decoded(t, packet)
				got = append(got, control{c.Kind, time.Since(started)})
			}
			seen <- got
		}()
		_, err := memberruns.RunCommands(t.Context(), pair.Hub, pair.HubIn, vm.Stop{Interrupted: interrupted}, nil,
			func(reply wire.CommandReplyJson, err error) (wire.CommandReplyJson, error) { return reply, err }, discard())
		got := <-seen
		if len(got) != 2 || got[0] != (control{memberrun.ControlInterrupt, 0}) ||
			got[1] != (control{memberrun.ControlStop, interruptAndStop}) {
			t.Fatalf("the runner was asked %+v", got)
		}
		// The Hub gives up as it does on a stop; the run, which no forced
		// stop cancelled, is said to be interrupted for the stop by the
		// dispatch. It gave up only after the stop.
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("the Hub ended with %v", err)
		}
		if elapsed := time.Since(started); elapsed < interruptAndStop {
			t.Fatalf("the Hub gave up after %v", elapsed)
		}
	})
}

// A forced stop takes the runner's result as it came, without waiting for
// a write the member window accepted and that never ends.
func TestAForcedStopTakesTheResultWithoutWaitingForAnAcceptedWrite(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	pair := memberruntest.Paired(t, ctx, nil)
	started, never := make(chan struct{}), make(chan struct{})
	defer close(never)
	// A write that never finishes on its own.
	broker := host.NewNativeBroker(context.Background(), invocation,
		func(context.Context, []string, string, host.Invocation) host.MemberResult {
			close(started)
			<-never
			return host.MemberResult{}
		}, nil)
	grant := broker.Activate()
	go broker.Execute(ctx, request("publish", grant))
	<-started
	cancelled, settling := make(chan struct{}), make(chan struct{})
	go func() {
		if err := pair.Runner.SendControl(encode(t, memberrun.Control{Kind: memberrun.ControlFinish, Finish: memberrun.Finish{
			Reply: memberrun.MemberReply{Failure: &memberrun.RemoteFailure{Runtime: true, Text: "fixture"}}}}, nil)); err != nil {
			t.Error(err)
		}
		// The stop comes once the Hub has the result.
		<-settling
		close(cancelled)
	}()
	packet, err := memberruns.RunCommands(ctx, pair.Hub, pair.HubIn, vm.Stop{Cancelled: cancelled}, nil,
		func(reply wire.CommandReplyJson, err error) (wire.CommandReplyJson, error) {
			close(settling)
			broker.Settle()
			return reply, err
		}, discard())
	if err != nil {
		t.Fatal(err)
	}
	if control, _ := decoded(t, packet); control.Kind != memberrun.ControlFinish || control.Finish.Reply.Failure == nil {
		t.Fatalf("the Hub took %+v", control)
	}
}

// A stopped run, and one whose tool timed out, returns its session and the
// tool state the entry generated with the result. The runner keeps the
// run's files until the Hub acknowledged it, then removes them.
func TestStoppingOrTimingOutReturnsSessionFilesBeforeAcknowledgingAndCleaningUp(t *testing.T) {
	for _, cancelled := range []bool{true, false} {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		pair := memberruntest.Paired(t, ctx, nil)
		runnerStop := client.NewMemberStop(pair.Runner.Context())
		runnerRoot, hubRoot := t.TempDir(), t.TempDir()
		inputs, err := memberrun.Pack(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		files, err := client.ReceiveMemberRunFiles(runnerRoot, inputs)
		if err != nil {
			t.Fatal(err)
		}
		directory := files.Dir
		if err := os.WriteFile(filepath.Join(files.Returned, "7"), []byte("current session"), 0o644); err != nil {
			t.Fatal(err)
		}
		generated := filepath.Join(files.Staged, "account-state")
		if err := os.WriteFile(generated, []byte("current settings"), 0o644); err != nil {
			t.Fatal(err)
		}
		acknowledged := make(chan bool, 1)
		hubCancel := make(chan struct{})
		var wg sync.WaitGroup
		wg.Go(func() {
			var reply wire.CommandReplyJson
			var failed error
			if cancelled {
				<-runnerStop.VM().Cancelled
				failed = &vm.Failure{Key: "cli.server.member_runner_interrupted"}
			} else if err := wire.Read([]byte(`{"text_output":"","failure":{"command":false,"type":"AgentRuntimeError",`+
				`"message":"timed out","cli_agent_result":{"error_category":"timeout"}}}`), &reply); err != nil {
				t.Error(err)
			}
			if err := files.SendResult([][2]string{{generated, filepath.Join(files.Returned, "8")}}, reply, failed, nil, "en",
				pair.Runner, acknowledged); err != nil {
				t.Error(err)
			}
			for name, content := range map[string]string{"session": "current session", "state": "current settings"} {
				if data, err := os.ReadFile(filepath.Join(hubRoot, name)); err != nil || string(data) != content {
					t.Errorf("the Hub's %s: %q %v", name, data, err)
				}
			}
			files.Close()
		})
		wg.Go(func() {
			if cancelled {
				close(hubCancel)
			}
			packet, err := memberruns.RunCommands(ctx, pair.Hub, pair.HubIn, vm.Stop{Cancelled: hubCancel}, nil,
				func(reply wire.CommandReplyJson, err error) (wire.CommandReplyJson, error) { return reply, err }, discard())
			if err != nil {
				t.Error(err)
				return
			}
			if info, err := os.Stat(directory); err != nil || !info.IsDir() {
				t.Error("the runner cleaned up before the Hub acknowledged")
			}
			// The Hub takes the result's files to their places, then
			// acknowledges it.
			control, archive := decoded(t, packet)
			reply := control.Finish.Reply
			if control.Kind != memberrun.ControlFinish || cancelled != (reply.Failure != nil) ||
				!cancelled && !jsonHasFailure(t, reply.Reply) {
				t.Errorf("the result was %+v", control)
			}
			received := t.TempDir()
			if err := memberrun.Unpack(archive, received, 1<<20); err != nil {
				t.Error(err)
			}
			for index, name := range map[string]string{"7": "session", "8": "state"} {
				data, err := os.ReadFile(filepath.Join(received, index))
				if err == nil {
					err = os.WriteFile(filepath.Join(hubRoot, name), data, 0o644)
				}
				if err != nil {
					t.Error(err)
				}
			}
			if err := pair.Hub.SendControl(encode(t, memberrun.Control{Kind: memberrun.ControlFinished}, nil)); err != nil {
				t.Error(err)
			}
		})
		client.ServeUntilFinished(environment.NewGuestProcesses(), pair.Runner, pair.RunnerIn, runnerStop, "en",
			acknowledged, map[uint64]string{}, runnerRoot)
		wg.Wait()
		if _, err := os.Stat(directory); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the run's files stay: %v", err)
		}
		if entries, err := os.ReadDir(filepath.Join(runnerRoot, "runs")); err != nil || len(entries) != 0 {
			t.Errorf("the runs left %v %v", entries, err)
		}
		cancel()
	}
}

// jsonHasFailure is whether the command reply names a failure.
func jsonHasFailure(t *testing.T, reply []byte) bool {
	t.Helper()
	var read wire.CommandReplyJson
	return wire.Read(reply, &read) == nil && read.Failure != nil
}
