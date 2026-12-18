package memberruns

import (
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/protocol/memberrun"
	"guildbotics/go/internal/protocol/memberrun/memberruntest"
	"guildbotics/go/internal/vm"
	"guildbotics/go/internal/wire"
)

// runnerSide plays a runner's worker on the run's relay: it reads the
// Hub's controls and answers them.
type runnerSide struct {
	t    *testing.T
	pair memberruntest.Pair
}

// next is the Hub's next control and its payload.
func (r runnerSide) next() (memberrun.Control, []byte) {
	r.t.Helper()
	packet, open := <-r.pair.RunnerIn
	if !open {
		r.t.Fatal("the relay closed")
	}
	control, payload, err := memberrun.Decode(packet)
	if err != nil {
		r.t.Fatal(err)
	}
	return control, payload
}

// send answers the Hub with control and payload.
func (r runnerSide) send(control memberrun.Control, payload []byte) {
	r.t.Helper()
	packet, err := memberrun.Encode(control, payload)
	if err == nil {
		err = r.pair.Runner.SendControl(packet)
	}
	if err != nil {
		r.t.Fatal(err)
	}
}

// The Hub relays its member processes and session checkpoints to the
// runner until the runner returns the run's result, which it takes once
// the member window's writes settle.
func TestTheHubRelaysProcessesAndCheckpointsUntilTheRunnersResultSettles(t *testing.T) {
	ctx := t.Context()
	pair := memberruntest.Paired(t, ctx, nil)
	runner := runnerSide{t, pair}
	root := t.TempDir()
	sessions, baseline := filepath.Join(root, "sessions"), filepath.Join(root, "staged", "0")
	if err := os.MkdirAll(baseline, 0o755); err != nil {
		t.Fatal(err)
	}
	lease := NewLease("run", "runner", "slot", "recipe")
	requests := make(chan checkpoint)
	out := output{index: 0, path: sessions, baseline: baseline, session: true, tool: "codex", patterns: []string{"rollout-*-{id}.jsonl"}}
	log := slog.New(slog.DiscardHandler)
	b := &commandBridge{relay: pair.Hub, incoming: pair.HubIn, lease: lease, log: log,
		captures: &captures{lease: lease, outputs: []output{out}, restored: &RestoredFiles{}, requests: requests, log: log}}
	processes := environment.NewGuestProcesses()
	jobs, err := processes.Take()
	if err != nil {
		t.Fatal(err)
	}
	settledWith := make(chan wire.CommandReplyJson, 1)
	s := &settling{settle: func(reply wire.CommandReplyJson, err error) (wire.CommandReplyJson, error) {
		settledWith <- reply
		return reply, err
	}}
	ran := make(chan error, 1)
	var packet []byte
	go func() {
		var err error
		packet, err = b.run(ctx, vm.Stop{}, jobs, s)
		ran <- err
	}()

	type executed struct {
		output vm.Output
		err    error
	}
	process := make(chan executed, 1)
	go func() {
		output, err := processes.Execute(ctx, vm.GuestProcess{Argv: []string{"git", "status"}, Cwd: "/work", Limit: 16})
		process <- executed{output, err}
	}()
	control, stdin := runner.next()
	if control.Kind != memberrun.ControlRun || !slices.Equal(control.Run.Argv, []string{"git", "status"}) || control.Run.Limit != 16 || len(stdin) != 0 {
		t.Fatalf("%+v", control)
	}
	runner.send(memberrun.Control{Kind: memberrun.ControlOutput, Output: memberrun.Output{Code: 1, StdoutLen: 3}}, []byte("outerr"))
	if got := <-process; got.err != nil || got.output.Code != 1 || string(got.output.Stdout) != "out" || string(got.output.Stderr) != "err" {
		t.Fatalf("%+v", got)
	}

	saved := make(chan checkpointResult, 1)
	go func() {
		request := checkpoint{tool: "codex", id: "one", reply: make(chan checkpointResult, 1),
			persist: func() (any, error) { return "persisted", nil }}
		requests <- request
		saved <- <-request.reply
	}()
	control, _ = runner.next()
	if control.Kind != memberrun.ControlCaptureSession || control.CaptureSession.ID != "one" || control.CaptureSession.Index != 0 {
		t.Fatalf("%+v", control)
	}
	captured := filepath.Join(root, "captured")
	session := filepath.Join(captured, "2026", "rollout-x-one.jsonl")
	if err := os.MkdirAll(filepath.Dir(session), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(session, []byte("checkpoint"), 0o644); err != nil {
		t.Fatal(err)
	}
	archive, err := memberrun.Pack(captured)
	if err != nil {
		t.Fatal(err)
	}
	runner.send(memberrun.Control{Kind: memberrun.ControlSessionCaptured}, archive)
	if result := <-saved; result.err != nil || result.value != "persisted" {
		t.Fatalf("%+v", result)
	}
	if data, err := os.ReadFile(filepath.Join(sessions, "2026", "rollout-x-one.jsonl")); err != nil || string(data) != "checkpoint" {
		t.Fatalf("the checkpoint was not stored: %q %v", data, err)
	}

	runner.send(memberrun.Control{Kind: memberrun.ControlFinish, Finish: memberrun.Finish{
		Reply: memberrun.MemberReply{Reply: []byte(`{"text_output":"done"}`)}}}, archive)
	if err := <-ran; err != nil {
		t.Fatal(err)
	}
	if reply := <-settledWith; reply.TextOutput != "done" {
		t.Fatalf("settled %+v", reply)
	}
	if finished, _, err := finishResult(lease, log, packet); err != nil || finished.Reply.Failure != nil {
		t.Fatalf("the result is not the runner's: %v", err)
	}
	jobs.Close()
	jobs.Done()
}
