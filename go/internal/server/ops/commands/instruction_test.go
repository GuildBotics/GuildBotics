package commands

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/host"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/protocol/memberrun"
	"guildbotics/go/internal/server/ops/toollogin"
	"guildbotics/go/internal/wire"
)

func runnerWindow(t *testing.T, w environment.Window) environment.Window {
	t.Helper()
	hub := memberrun.NewRelay(t.Context(), []uint16{w.Port})
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(rw, r, nil)
		if err == nil {
			hub.Connect(conn, make(chan []byte))
		}
	}))
	t.Cleanup(server.Close)
	t.Cleanup(hub.Stop)
	conn, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	runner := memberrun.NewRelay(t.Context(), nil)
	t.Cleanup(runner.Stop)
	go runner.Connect(conn, make(chan []byte))
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go runner.Listen(listener, w.Port)
	w.Port = uint16(listener.Addr().(*net.TCPAddr).Port)
	return w
}

func TestSteerThroughRunnerWindow(t *testing.T) {
	root := t.TempDir()
	log := slog.New(slog.DiscardHandler)
	recorder := observability.NewRecorder(log)
	diagnostics := recorder.Diagnostics(root)
	trace := observability.OpenTrace(diagnostics, "command")
	tool, _ := toollogin.Find("claude")
	started := Started{trace: trace, setting: Setting{Workspace: root, Log: log, Recorder: recorder}, runner: &Runner{
		ToolLogin:     claudeService(t, root, tool, nil),
		MemberHandler: func(string, *environment.GuestProcesses) host.Handler { return nil },
	}}
	guest := wire.ResolvedGuestJson{Brains: wire.ResolvedGuestJsonBrains{"primary": {Kind: wire.ResolvedBrainKindAiCli, Definition: wire.ResolvedBrainDefinition{"adapter": []byte(`"claude"`)}}}}
	placed := Placed{Runner: "test", Checkpoint: func(context.Context, string, string, func() (any, error)) (any, error) { return nil, nil }}
	run := trace.ID()
	session, closeSession, err := started.commandSession(t.Context(), environment.Command{RunID: run, Workspace: root}, &guest, &placed)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeSession)
	session.Prepared(&environment.Shape{WorkMounts: map[string]bool{"/work": true}})
	call := turnCaller(runnerWindow(t, session.Window))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	begin := call(ctx, "begin_turn", `{"tool":"claude","cwd":"/work"}`)
	if begin.result.Grant == "" || len(begin.result.Files) == 0 {
		t.Fatalf("remote begin: %d %v", begin.code, begin.err)
	}
	grant := fmt.Sprintf(`{"turn_grant":%q}`, begin.result.Grant)
	if Steer(ctx, run, "no waiter") {
		t.Fatal("accepted without a waiter")
	}
	for _, ok := range []bool{false, true} {
		reply := make(chan turnResponse, 1)
		go func() { reply <- call(ctx, "wait_instruction", grant) }()
		delivered := make(chan bool, 1)
		attempt, stop := context.WithCancel(ctx)
		go func() {
			for attempt.Err() == nil {
				if Steer(attempt, run, "change") {
					delivered <- true
					return
				}
				select {
				case <-attempt.Done():
				case <-time.After(time.Millisecond):
				}
			}
			delivered <- false
		}()
		msg := <-reply
		if msg.result.Text != "change" || msg.result.ID == "" {
			t.Fatalf("wait: %d %v", msg.code, msg.err)
		}
		ack := call(ctx, "instruction_ack", fmt.Sprintf(`{"turn_grant":%q,"id":%q,"delivered":%t}`, begin.result.Grant, msg.result.ID, ok))
		if !ok {
			stop()
		}
		if ack.code != 200 || <-delivered != ok {
			t.Fatalf("delivery %v: %d", ok, ack.code)
		}
		stop()
		event, err := diagnostics.Event(run, "cli_agent.request")
		if err != nil || (event != nil) != ok || ok && objectField(event, "payload")["prompt"] != "change" {
			t.Fatalf("record for %v: %v %v", ok, event, err)
		}
	}
	if call(ctx, "end_turn", grant).code != 200 || Steer(ctx, run, "late") || call(ctx, "wait_instruction", grant).code == 200 {
		t.Fatal("ended turn still accepts instructions")
	}
}
