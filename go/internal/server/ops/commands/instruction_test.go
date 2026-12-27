package commands

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/config/configtest"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/choicetest"
	"guildbotics/go/internal/environment/host"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/protocol/memberrun"
	"guildbotics/go/internal/server/ops/execution"
	memberops "guildbotics/go/internal/server/ops/member"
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
	w := branviltest.NewWorld(t, nil)
	if err := w.Service.App.RegisterExecutionRoot(root, branviltest.WS); err != nil {
		t.Fatal(err)
	}
	url := w.Want(201, "POST", w.RepoPath()+"/tickets", w.Owner, map[string]any{"title": "active", "assignee": "mira"}).S("url")
	identity := t.TempDir()
	for path, data := range map[string]string{
		filepath.Join(root, ".guildbotics/state/chat_state/local/mira/pending_events/general.json"): `{"events":[
 {"event_id":"two","message_id":"2","thread_id":"thread","occurred_at":"2026-05-01T00:00:02Z","author_id":"local-casey","text":"next message"},
 {"event_id":"one","message_id":"1","thread_id":"thread","occurred_at":"2026-05-01T00:00:01Z","author_id":"local-casey","text":"最初の指示"}]}`,
		filepath.Join(root, ".guildbotics/config/team/project.yml"):                    "language: en\nservices: {ticket_service: {name: branvil}}\n",
		filepath.Join(root, ".guildbotics/config/team/members/mira/member.yml"):        "is_active: true\n",
		filepath.Join(identity, ".guildbotics/config/team/members/mira/identity.yml"):  "person_id: mira\nname: Mira\nperson_type: agent\n",
		filepath.Join(root, ".guildbotics/config/team/members/casey/member.yml"):       "is_active: false\n",
		filepath.Join(identity, ".guildbotics/config/team/members/casey/identity.yml"): "person_id: casey\nname: Casey\nperson_type: human\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	log := slog.New(slog.DiscardHandler)
	recorder := observability.NewRecorder(log)
	diagnostics := recorder.Diagnostics(root)
	trace := observability.OpenTrace(diagnostics, "command")
	tool, _ := toollogin.Find("claude")
	boundary := new(execution.Boundary)
	started := Started{trace: trace, setting: Setting{IdentityRoot: identity, Workspace: root, Log: log, Recorder: recorder}, runner: &Runner{
		Boundary: boundary, ToolLogin: claudeService(t, root, tool, nil),
		MemberHandler: func(string, *environment.GuestProcesses) host.Handler { return nil },
	}}
	choicetest.Choose(t, started.runner.ToolLogin.Data, started.runner.ToolLogin.Package, "claude", nil, "test")
	guest := wire.ResolvedGuestJson{Brains: wire.ResolvedGuestJsonBrains{"primary": {Kind: wire.ResolvedBrainKindAiCli, Definition: wire.ResolvedBrainDefinition{"adapter": []byte(`"claude"`)}}}}
	placed := Placed{Runner: "test", Checkpoint: func(context.Context, string, string, func() (any, error)) (any, error) { return nil, nil }}
	run := trace.ID()
	session, closeSession, err := started.commandSession(t.Context(), environment.Command{RunID: run, Workspace: root}, &guest, &placed, nil)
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
	// A rejected message stays ahead of subsequent events on the same work.
	store := observability.OpenRunStore(root)
	if err := base.NewSharedWrites(started.setting.IdentityRoot, root).Transaction(func(w *base.Writer) error {
		_, err := store.Start(w, observability.RunRecord{RunID: run, WorkKind: "ticket", MemberID: "mira", StartedAt: base.FormatRFC3339(time.Now()), ExecutionMode: observability.Autonomous, Status: observability.Running, DeviceID: "test"}, observability.Redactor{})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	service := memberops.Service{Workspace: root, IdentityRoot: identity, Data: t.TempDir(), MachineName: "test", Keychain: configtest.UntouchableKeychain(t), Branvil: w.Service.App, Recorder: recorder, Boundary: boundary, Offer: started.runner.Offer}
	boundary.Claim(run, execution.Item(root, "mira", "ticket", url))
	forwardLocalChat(t, service, url)
	first := call(ctx, "wait_instruction", grant)
	if !strings.Contains(first.result.Text, "最初の指示") || call(ctx, "instruction_ack", fmt.Sprintf(`{"turn_grant":%q,"id":%q,"delivered":false}`, begin.result.Grant, first.result.ID)).code != 200 {
		t.Fatal(first)
	}
	// The same turn should receive live steering, not either queued chat.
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
	if call(ctx, "end_turn", grant).code != 200 {
		t.Fatal("could not end first turn")
	}
	begin = call(ctx, "begin_turn", `{"tool":"claude","cwd":"/work"}`)
	grant = fmt.Sprintf(`{"turn_grant":%q}`, begin.result.Grant)
	for index, want := range []string{"最初の指示", "next message"} {
		msg := call(ctx, "wait_instruction", grant)
		if msg.code != 200 || !strings.Contains(msg.result.Text, want) {
			t.Fatalf("instruction %d: %+v", index, msg)
		}
		if call(ctx, "wait_instruction", grant).code == 200 {
			t.Fatal("accepted later input before acknowledgment")
		}
		ack := call(ctx, "instruction_ack", fmt.Sprintf(`{"turn_grant":%q,"id":%q,"delivered":true}`, begin.result.Grant, msg.result.ID))
		if ack.code != 200 {
			t.Fatal(ack)
		}
	}
	detail, err := diagnostics.TraceDetail(run, nil)
	if err != nil {
		t.Fatal(err)
	}
	var recorded int
	for _, raw := range detail.(map[string]any)["records"].([]any) {
		event := raw.(map[string]any)
		if event["type"] == "cli_agent.request" && objectField(event, "payload")["prompt"] == first.result.Text {
			recorded++
		}
	}
	if recorded != 1 {
		t.Fatalf("first chat recorded %d times", recorded)
	}
	send := func(ctx context.Context, body string) protocol.MemberResult {
		return service.Execute(ctx, protocol.MemberRequest{Arguments: []string{"task", "instruct", "--person", "mira", "--issue-url", url, "--content-stdin"}, Stdin: body}, false, nil, nil).Result
	}
	check := func(res protocol.MemberResult, status, id string) {
		t.Helper()
		var got map[string]any
		if res.ExitCode != 0 || base.DecodeJSON([]byte(res.Stdout), &got) != nil || got["status"] != status || got["run_id"] != id || got["url"] != url {
			t.Fatal(res.Stderr, res.Stdout)
		}
	}
	// With no waiter an expired request must not reach the next poll.
	service.InstructionDeadline = time.Now().Add(50 * time.Millisecond)
	check(send(ctx, "withdraw me"), "not_started", "")
	service.InstructionDeadline = time.Time{}
	for _, want := range []string{"offered", "not_started", "injected"} {
		original := "変更を止めてください " + want
		attempt, stop := context.WithCancel(ctx)
		result := make(chan protocol.MemberResult, 1)
		go func() { result <- send(attempt, original) }()
		msg := call(ctx, "wait_instruction", grant)
		if msg.code != 200 || !strings.Contains(msg.result.Text, original) {
			stop()
			t.Fatal(msg.code, msg.result.Text)
		}
		if want == "offered" {
			stop()
			check(<-result, want, run)
		}
		ack := call(ctx, "instruction_ack", fmt.Sprintf(`{"turn_grant":%q,"id":%q,"delivered":%t}`, begin.result.Grant, msg.result.ID, want != "not_started"))
		if want == "not_started" {
			check(<-result, want, "")
		} else if want == "injected" {
			check(<-result, want, run)
		}
		stop()
		if ack.code != 200 {
			t.Fatal(ack)
		}
	}
	// The turn still holds the item while stopping.
	pause := execution.Instruction{Kind: "ticket", URL: url, Owner: "mira", Event: "stop", Action: "pause", Position: "3"}
	if err := boundary.Instructions.Enqueue(root, []execution.Instruction{pause}, func(rows []execution.Instruction) error {
		return started.setting.AppendEvidence(store, run, "work_instruction", rows)
	}); err != nil {
		t.Fatal(err)
	}
	res := send(ctx, "do not queue")
	check(res, "not_started", "")
	if !strings.Contains(res.Stdout, base.T("en", "cli.member.instruct_paused", "url", url)) {
		t.Fatal(res.Stdout)
	}
	record, err := store.Read(run)
	if err != nil {
		t.Fatal(err)
	}
	var direct []string
	for _, v := range record.ProviderEvidence {
		e, _ := v.(map[string]any)
		if e["type"] != "instruction_delivered" {
			continue
		}
		rows, err := execution.ReadInstructions(e["payload"])
		if err != nil {
			t.Fatal(err)
		}
		for _, i := range rows {
			if i.Service == "member" {
				direct = append(direct, i.Text)
			}
		}
	}
	if !slices.Equal(direct, []string{"変更を止めてください offered", "変更を止めてください injected"}) {
		t.Fatal(direct)
	}
	var restored execution.Instructions
	if pending, err := restored.Pending(root, "mira"); err != nil || len(pending) != 0 {
		t.Fatal(pending, err)
	}
	if call(ctx, "end_turn", grant).code != 200 || Steer(ctx, run, "late") || call(ctx, "wait_instruction", grant).code == 200 {
		t.Fatal("ended turn still accepts instructions")
	}
}

func forwardLocalChat(t *testing.T, service memberops.Service, url string) {
	t.Helper()
	inv := &host.Invocation{PersonID: "mira", RunID: "chat-run", WorkKind: "chat", WorkIdentity: "thread", ChatSubject: &wire.ChatSubject{Service: "local", ChannelID: "general", ThreadID: "thread", EventID: "one", SelfUserID: "local-mira"}}
	now := time.Now()
	at := base.FormatRFC3339(now)
	if err := base.NewSharedWrites(service.IdentityRoot, service.Workspace).Transaction(func(w *base.Writer) error {
		record := observability.RunRecord{RunID: inv.RunID, WorkKind: "chat", MemberID: "mira", StartedAt: at, ExecutionMode: observability.Autonomous, Status: observability.Running, DeviceID: "test"}
		_, err := observability.OpenRunStore(service.Workspace).Append(w, record, map[string]any{"kind": "evidence", "evidence_type": "chat_batch", "payload": map[string]any{"event_ids": []string{"one"}}}, at, observability.Redactor{})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := memberops.NewReceiverHeartbeat(service.Workspace).Save("local", "mira", "general", "ready", now, now); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"chat", "updates"}, {"task", "forward", "--kind", "ticket", "--url", url}} {
		res := service.Execute(t.Context(), protocol.MemberRequest{Arguments: append(args, "--person", "mira")}, false, nil, inv).Result
		if res.ExitCode != 0 {
			t.Fatal(res.Stderr)
		}
	}
}

func TestAcceptedPauseSurvivesDeliveryRecordFailure(t *testing.T) {
	root := t.TempDir()
	b := new(execution.Boundary)
	const run = "resumed"
	primary := execution.Item(root, "mira", "command", "original")
	b.Claim(run, primary)
	pause := execution.Instruction{Owner: "mira", Kind: "pull_request", URL: "pull", Service: "local", Action: "pause", Event: "stop", Position: "1"}
	b.Claim(run, pause.Work(root))
	if err := b.Instructions.Enqueue(root, []execution.Instruction{pause}, func([]execution.Instruction) error { return nil }); err != nil {
		t.Fatal(err)
	}
	// No run record exists, so appending delivery evidence will fail.
	s := &Started{runner: &Runner{Boundary: b}, setting: Setting{Workspace: root, IdentityRoot: t.TempDir(), Log: slog.New(slog.DiscardHandler)}}
	turn := turns{started: s, workspace: root, command: environment.Command{RunID: run}}
	msg, _, err := turn.queuedInstruction(&inbox{done: make(chan struct{})})
	if err != nil || msg == nil {
		t.Fatal(err)
	}
	msg.ack(true)
	later := execution.Instruction{Owner: "mira", Kind: "command", URL: "original", Service: "local", Event: "later", Position: "2"}
	if err := b.Instructions.Enqueue(root, []execution.Instruction{later}, func([]execution.Instruction) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if batch, _ := b.NextInstruction(run, nil); len(batch) != 0 {
		t.Fatal("stopping run consumed input on another claim", batch)
	}

	if stopped, err := b.Instructions.PausedFor(primary, run); err != nil || !stopped {
		t.Fatal(stopped, err)
	}
}
